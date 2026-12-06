//go:build windows

package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openclaw/wacli/internal/briefops"
	"golang.org/x/sys/windows"
)

type briefWindowsFileFacts struct {
	volume    uint64
	id        [16]byte
	device    uint64
	inode     uint64
	size      uint64
	modified  uint64
	directory bool
	finalPath string
}

func briefWindowsRefusal() error { return fmt.Errorf("unverified staged Windows file") }

func briefWindowsPath(path string) string {
	path = strings.TrimPrefix(path, "\\\\?\\")
	return strings.ToLower(strings.ReplaceAll(path, "/", "\\"))
}

func briefWindowsFacts(handle windows.Handle) (briefWindowsFileFacts, error) {
	var out briefWindowsFileFacts
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return out, briefWindowsRefusal()
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return out, briefWindowsRefusal()
	}
	var id [24]byte
	// FILE_ID_INFO contains the full64 volume serial and128-bit file identity.
	if err := windows.GetFileInformationByHandleEx(handle, 18, &id[0], uint32(len(id))); err != nil {
		return out, briefWindowsRefusal()
	}
	out.volume = binary.LittleEndian.Uint64(id[:8])
	copy(out.id[:], id[8:])
	out.device = uint64(info.VolumeSerialNumber)
	out.inode = uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	// The existing wire carries uint64 IDs. Refuse unsupported128-bit projections.
	if binary.LittleEndian.Uint64(out.id[8:]) != 0 || binary.LittleEndian.Uint64(out.id[:8]) != out.inode || out.inode == 0 {
		return out, briefWindowsRefusal()
	}
	out.size = uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
	out.modified = uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	out.directory = info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	buffer := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
	if err != nil || n == 0 || n >= uint32(len(buffer)) {
		return out, briefWindowsRefusal()
	}
	out.finalPath = windows.UTF16ToString(buffer[:n])
	return out, nil
}

func briefWindowsPathFacts(path string) (briefWindowsFileFacts, error) {
	var out briefWindowsFileFacts
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return out, briefWindowsRefusal()
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return out, briefWindowsRefusal()
	}
	defer windows.CloseHandle(handle)
	out, err = briefWindowsFacts(handle)
	if err != nil {
		return out, err
	}
	buffer := make([]uint16, 32768)
	n, err := windows.GetLongPathName(name, &buffer[0], uint32(len(buffer)))
	if err != nil || n == 0 || n >= uint32(len(buffer)) || briefWindowsPath(windows.UTF16ToString(buffer[:n])) != briefWindowsPath(out.finalPath) {
		return out, briefWindowsRefusal()
	}
	return out, nil
}

func briefWindowsSameFile(a, b briefWindowsFileFacts) bool {
	return a.volume == b.volume && a.id == b.id && briefWindowsPath(a.finalPath) == briefWindowsPath(b.finalPath)
}

func briefFileIdentityMatches(fileHandle *os.File, opened os.FileInfo, file briefops.File) bool {
	if file.ExpectedDevice == nil || file.ExpectedInode == nil || *file.ExpectedInode == 0 {
		return false
	}
	facts, err := briefWindowsFacts(windows.Handle(fileHandle.Fd()))
	return err == nil && !facts.directory && facts.device == *file.ExpectedDevice && facts.inode == *file.ExpectedInode && facts.size == uint64(opened.Size())
}

func openBriefFileNoFollow(path string) (*os.File, error) {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' || !((volume[0] >= 'a' && volume[0] <= 'z') || (volume[0] >= 'A' && volume[0] <= 'Z')) || !filepath.IsAbs(path) || len(path) > 4096 || strings.Contains(path[2:], ":") {
		return nil, briefWindowsRefusal()
	}
	parts := strings.Split(strings.ReplaceAll(path[3:], "/", "\\"), "\\")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, briefWindowsRefusal()
		}
	}
	type snapshot struct {
		path  string
		facts briefWindowsFileFacts
	}
	before := make([]snapshot, 0, len(parts))
	cursor := volume + "\\"
	for i, part := range parts {
		cursor = filepath.Join(cursor, part)
		facts, err := briefWindowsPathFacts(cursor)
		if err != nil || (i < len(parts)-1 && !facts.directory) || (i == len(parts)-1 && facts.directory) {
			return nil, briefWindowsRefusal()
		}
		before = append(before, snapshot{cursor, facts})
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, briefWindowsRefusal()
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, briefWindowsRefusal()
	}
	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		windows.CloseHandle(handle)
		return nil, briefWindowsRefusal()
	}
	verified := false
	defer func() {
		if !verified {
			file.Close()
		}
	}()
	held, err := briefWindowsFacts(handle)
	original := before[len(before)-1].facts
	if err != nil || held.directory || !briefWindowsSameFile(held, original) || held.size != original.size || held.modified != original.modified {
		return nil, briefWindowsRefusal()
	}
	for i, previous := range before {
		after, err := briefWindowsPathFacts(previous.path)
		if err != nil || !briefWindowsSameFile(after, previous.facts) {
			return nil, briefWindowsRefusal()
		}
		if i == len(before)-1 && (after.size != held.size || after.modified != held.modified || after.directory) {
			return nil, briefWindowsRefusal()
		}
	}
	verified = true
	return file, nil
}
