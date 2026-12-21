package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/google/uuid"
)

// Delete is a local operator action. The original selection, not a row
// number or a display name, must still identify the same closed project.
func Delete(root string, selected Info) error {
	base, err := projectRoot(root)
	if err != nil {
		return err
	}
	if uuid.Validate(selected.ID) != nil || selected.Name == "" {
		return errors.New("项目标识无效，请刷新")
	}
	dir := filepath.Join(base, folderName(selected.Name, selected.ID))
	if filepath.Dir(dir) != base || dir != selected.Dir {
		return errors.New("项目路径已变更，请刷新")
	}
	before, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return errors.New("项目目录无效")
	}
	// Windows Lstat loads the file ID lazily by name. Snapshot the handle
	// identity while the original directory is still at that name.
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	identity, err := handle.Stat()
	handle.Close()
	if err != nil || !os.SameFile(before, identity) {
		return errors.New("项目目录已变化")
	}
	for _, name := range []string{"project.db", ".lock"} {
		info, e := os.Lstat(filepath.Join(dir, name))
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return errors.New("项目文件无效")
		}
	}
	p, err := acquire(dir, "ro")
	if err != nil {
		return err
	}
	defer p.Close()
	current, err := readInfo(p.DB, dir)
	if err != nil {
		return err
	}
	if current != selected {
		return errors.New("项目已被替换，请刷新后重新选择")
	}
	if err = p.DB.Close(); err != nil {
		return err
	}
	// Detach the directory under the exclusive lock. A newly created
	// project at the old path must never be part of the recursive removal.
	tmp := filepath.Join(filepath.Dir(base), "temp")
	if err = os.MkdirAll(tmp, 0700); err != nil {
		return err
	}
	if err = realDir(tmp); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(tmp, "delete-project-")
	if err != nil {
		return err
	}
	defer os.Remove(staging)
	detached := filepath.Join(staging, "project")
	// Windows denies a directory rename while its lock handle is open.
	// Unpublish the database under the lock before releasing that handle.
	// A list/open racing the rename can no longer select the old project.
	dbPath, hidden := filepath.Join(dir, "project.db"), filepath.Join(staging, "project.db")
	if runtime.GOOS == "windows" {
		if err = os.Rename(dbPath, hidden); err != nil {
			return err
		}
		if err = p.Close(); err != nil {
			return errors.Join(err, os.Rename(hidden, dbPath))
		}
	}
	if err = os.Rename(dir, detached); err != nil {
		if runtime.GOOS == "windows" {
			return errors.Join(err, os.Rename(hidden, dbPath))
		}
		return err
	}
	moved, err := os.Lstat(detached)
	if err != nil || !os.SameFile(identity, moved) {
		return fmt.Errorf("项目目录已变化，未清除 %s", detached)
	}
	if err = p.Close(); err != nil {
		return err
	}
	if err = os.RemoveAll(detached); err != nil {
		return fmt.Errorf("项目已移出列表，清理 %s 失败：%w", detached, err)
	}
	if runtime.GOOS == "windows" {
		return os.Remove(hidden)
	}
	return nil
}
