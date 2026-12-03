//go:build unix

// Package securepath verifies the directory chain used by statistics storage.
package securepath

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// ResolveDirectory follows symlinks only through entries controlled by the
// current user or root. The caller must compare the opened directory to the
// returned identity before using it.
func ResolveDirectory(path string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", nil, fmt.Errorf("statistics directory path must be absolute and clean")
	}
	root := string(filepath.Separator)
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", nil, err
	}
	if err := checkACL(root, nil, false); err != nil {
		return "", nil, err
	}
	current, parent := root, rootInfo
	parts := strings.Split(path, root)
	links := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			current = filepath.Dir(current)
			parent, err = os.Lstat(current)
			if err != nil {
				return "", nil, err
			}
			continue
		}

		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			return "", nil, err
		}
		if !protectedEntry(parent, info) {
			return "", nil, fmt.Errorf("statistics directory path contains an entry replaceable by another user")
		}
		if err := checkACL(next, nil, false); err != nil {
			return "", nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 255 {
				return "", nil, fmt.Errorf("statistics directory path has too many symlinks")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", nil, err
			}
			if filepath.IsAbs(target) {
				current, parent = root, rootInfo
			}
			parts = slices.Concat(strings.Split(target, root), parts)
			continue
		}
		if !info.IsDir() {
			return "", nil, fmt.Errorf("statistics directory path contains a non-directory entry")
		}
		current, parent = next, info
	}
	if err := ValidateDirectory(current, parent); err != nil {
		return "", nil, err
	}
	return current, parent, nil
}

func validateDirectoryMode(info os.FileInfo) error {
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || !ownedByProcess(info) {
		return fmt.Errorf("statistics directory must be owned by the current user and not group- or world-writable")
	}
	return nil
}

func ValidateDirectory(path string, info os.FileInfo) error {
	if err := validateDirectoryMode(info); err != nil {
		return err
	}
	return checkACL(path, nil, true)
}

func ValidateFile(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !ownedByProcess(info) {
		return fmt.Errorf("statistics file must be a regular owner-only file owned by the current user")
	}
	return checkACL("", file, true)
}

func protectedEntry(parent, entry os.FileInfo) bool {
	parentUID, parentOK := fileUID(parent)
	effectiveUID := uint32(os.Geteuid())
	if !parentOK || parentUID != 0 && parentUID != effectiveUID {
		return false
	}
	if parent.Mode().Perm()&0022 == 0 {
		return true
	}
	entryUID, entryOK := fileUID(entry)
	return parent.Mode()&os.ModeSticky != 0 && entryOK && (entryUID == 0 || entryUID == effectiveUID)
}

func ownedByProcess(info os.FileInfo) bool {
	uid, ok := fileUID(info)
	return ok && uid == uint32(os.Geteuid())
}

func fileUID(info os.FileInfo) (uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Uid, true
}
