package tuner

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/norarrsgd/gosmos/internal/securepath"
)

const maxStatisticsFileBytes = 4 << 20

// File serializes access within this process; use one process per statistics file.
type File struct {
	path      string
	directory os.FileInfo
}

type fileLock struct {
	slot chan struct{}
	refs int
	path string
	info os.FileInfo
}

var locks struct {
	sync.Mutex
	active []*fileLock
}

func (f *File) lock(ctx context.Context) (*os.Root, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := f.openRoot()
	if err != nil {
		return nil, nil, err
	}
	info, _ := root.Lstat(filepath.Base(f.path))
	if err := root.Close(); err != nil {
		return nil, nil, err
	}
	unlock, err := lockStatisticsFile(ctx, f.path, info)
	if err != nil {
		return nil, nil, err
	}
	root, err = f.openRoot()
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return root, func() {
		root.Close()
		unlock()
	}, nil
}

func lockStatisticsFile(ctx context.Context, path string, info os.FileInfo) (func(), error) {
	locks.Lock()
	var l *fileLock
	for _, a := range locks.active {
		if info != nil && a.info != nil && os.SameFile(info, a.info) || strings.EqualFold(a.path, path) {
			l = a
			break
		}
	}
	if l == nil {
		l = &fileLock{slot: make(chan struct{}, 1), path: path}
		locks.active = append(locks.active, l)
	}
	if l.info == nil {
		l.info = info
	}
	l.refs++
	locks.Unlock()
	release := func() {
		locks.Lock()
		if l.refs--; l.refs == 0 {
			locks.active = slices.DeleteFunc(locks.active, func(a *fileLock) bool { return a == l })
		}
		locks.Unlock()
	}
	select {
	case l.slot <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-l.slot
			release()
			return nil, err
		}
		return func() { <-l.slot; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

func NewFile(path string) (*File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("statistics path must be absolute and clean")
	}
	dir, directory, err := securepath.ResolveDirectory(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	f := &File{path: filepath.Join(dir, name), directory: directory}
	root, err := f.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, _, err := openStatisticsFile(root, name)
	if err != nil {
		return nil, err
	}
	if file != nil {
		file.Close()
	}
	return f, nil
}

func (f *File) openRoot() (*os.Root, error) {
	root, err := os.OpenRoot(filepath.Dir(f.path))
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err == nil {
		switch {
		case !os.SameFile(f.directory, info):
			err = fmt.Errorf("statistics directory changed since opening")
		default:
			err = securepath.ValidateDirectory(filepath.Dir(f.path), info)
		}
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func openStatisticsFile(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("statistics file must be regular")
	}
	file, err := root.OpenFile(name, os.O_RDONLY|statisticsReadFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err == nil && !os.SameFile(info, opened) {
		err = fmt.Errorf("statistics file changed while opening")
	}
	if err == nil {
		err = securepath.ValidateFile(file, opened)
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, opened, nil
}

func (f *File) read(root *os.Root) ([]Sample, error) {
	name := filepath.Base(f.path)
	file, opened, err := openStatisticsFile(root, name)
	if err != nil || file == nil {
		return nil, err
	}
	defer file.Close()
	if opened.Size() > maxStatisticsFileBytes {
		return nil, fmt.Errorf("statistics file exceeds %d bytes", maxStatisticsFileBytes)
	}
	b, err := io.ReadAll(io.LimitReader(file, maxStatisticsFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxStatisticsFileBytes {
		return nil, fmt.Errorf("statistics file exceeds %d bytes", maxStatisticsFileBytes)
	}
	var rows []Sample
	if err = json.Unmarshal(b, &rows); err != nil {
		backup, backupName, backupErr := newStatisticsTemp(root, ".gosmos-corrupt-")
		if backupErr != nil {
			return nil, backupErr
		}
		if backupErr = backup.Close(); backupErr == nil {
			backupErr = root.Rename(name, backupName)
		}
		if backupErr != nil {
			root.Remove(backupName)
			return nil, backupErr
		}
		return nil, nil
	}
	return rows, nil
}

func (f *File) Samples(ctx context.Context, hash string, since time.Time) ([]Sample, error) {
	root, unlock, err := f.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, err := f.read(root)
	return appendFiltered([]Sample{}, rows, hash, since), err
}

func (f *File) Record(ctx context.Context, s Sample) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(s); err != nil {
		return err
	}
	root, unlock, err := f.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := f.read(root)
	if err != nil {
		return err
	}
	rows = append(rows, s)
	if len(rows) > 1000 {
		rows = rows[len(rows)-1000:]
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if len(b) > maxStatisticsFileBytes {
		return fmt.Errorf("statistics file exceeds %d bytes", maxStatisticsFileBytes)
	}
	tmp, tmpName, err := newStatisticsTemp(root, ".gosmos-stats-")
	if err != nil {
		return err
	}
	defer root.Remove(tmpName)
	if _, err = tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return root.Rename(tmpName, filepath.Base(f.path))
}

func newStatisticsTemp(root *os.Root, prefix string) (*os.File, string, error) {
	name := prefix + rand.Text()
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, "", err
	}
	info, err := f.Stat()
	if err == nil {
		err = securepath.ValidateFile(f, info)
	}
	if err != nil {
		f.Close()
		root.Remove(name)
		return nil, "", err
	}
	return f, name, nil
}
