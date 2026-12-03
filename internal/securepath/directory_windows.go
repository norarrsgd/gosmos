package securepath

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	deleteChild  = 0x40
	pathMutation = windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA | windows.FILE_WRITE_DATA |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | deleteChild
)

func ResolveDirectory(path string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", nil, fmt.Errorf("statistics directory path must be absolute and clean")
	}
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return "", nil, fmt.Errorf("statistics directory requires a drive-letter path")
	}
	current := volume + string(filepath.Separator)
	parts := strings.Split(path[len(current):], string(filepath.Separator))
	if err := checkDirectoryACL(current, false); err != nil {
		return "", nil, err
	}
	for _, part := range parts {
		if part != "" {
			current = filepath.Join(current, part)
			if err := checkDirectoryACL(current, false); err != nil {
				return "", nil, err
			}
		}
	}
	info, err := os.Lstat(current)
	if err != nil {
		return "", nil, err
	}
	if err := ValidateDirectory(current, info); err != nil {
		return "", nil, err
	}
	return current, info, nil
}

func ValidateDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() {
		return fmt.Errorf("statistics directory path contains a non-directory entry")
	}
	return checkDirectoryACL(path, true)
}

func ValidateFile(file *os.File, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("statistics file must be regular")
	}
	handle := windows.Handle(file.Fd())
	defer runtime.KeepAlive(file)
	var native windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &native); err != nil {
		return err
	}
	if native.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("statistics file must not be a reparse point")
	}
	return checkWindowsACL(handle, privateFileAccess, false)
}

const privateFileAccess = pathMutation | windows.FILE_APPEND_DATA | windows.FILE_READ_DATA | windows.GENERIC_READ

func checkDirectoryACL(path string, private bool) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return fmt.Errorf("opening statistics directory ACL: %w", err)
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("statistics directory requires a directory without reparse points")
	}
	rights := windows.ACCESS_MASK(pathMutation)
	if private {
		rights |= windows.FILE_APPEND_DATA
	}
	return checkWindowsACL(handle, rights, private)
}

func checkWindowsACL(handle windows.Handle, rights windows.ACCESS_MASK, protectChildFiles bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !trustedWindowsSID(owner, user.User.Sid) {
		return fmt.Errorf("statistics path has an untrusted owner")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("statistics path requires an explicit access policy")
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		flags := ace.Header.AceFlags
		inheritedByFiles := protectChildFiles && flags&windows.OBJECT_INHERIT_ACE != 0
		if flags&windows.INHERIT_ONLY_ACE != 0 && !inheritedByFiles || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("unsupported statistics path access rule")
		}
		// nosemgrep: go.lang.security.audit.use-of-unsafe-block
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if (ace.Mask&rights != 0 || inheritedByFiles && ace.Mask&privateFileAccess != 0) &&
			!trustedWindowsSID(sid, user.User.Sid) &&
			!sid.IsWellKnown(windows.WinCreatorOwnerRightsSid) &&
			!(flags&windows.INHERIT_ONLY_ACE != 0 && sid.IsWellKnown(windows.WinCreatorOwnerSid)) {
			return fmt.Errorf("statistics path grants access to an untrusted principal")
		}
	}
	return nil
}

func trustedWindowsSID(sid, user *windows.SID) bool {
	const trustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	return sid.Equals(user) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		sid.IsWellKnown(windows.WinLocalSystemSid) || sid.String() == trustedInstaller
}
