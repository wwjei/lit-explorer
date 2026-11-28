//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"
)

var finalPathByHandle = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFinalPathNameByHandleW")

// resolveMountPoints 让系统给出打开该路径后真正指向的位置。
// Go 1.23 起 filepath.EvalSymlinks 不再展开 Windows 的 junction（挂载点），
// 只靠它会让工作区里指向外部的 junction 越过授权边界。
// 任何一步失败都返回错误：保留原样的 junction 路径会让它按字面位置通过授权检查。
func resolveMountPoints(path string) (string, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(handle)
	buf := make([]uint16, 512)
	for {
		n, _, callErr := finalPathByHandle.Call(uintptr(handle), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		switch {
		case n == 0:
			return "", callErr
		case int(n) >= len(buf):
			buf = make([]uint16, n+1)
		default:
			return trimExtendedPrefix(syscall.UTF16ToString(buf[:n])), nil
		}
	}
}

func trimExtendedPrefix(final string) string {
	const unc, dos = `\\?\UNC\`, `\\?\`
	switch {
	case strings.HasPrefix(final, unc):
		return `\\` + final[len(unc):]
	case strings.HasPrefix(final, dos):
		return final[len(dos):]
	}
	return final
}
