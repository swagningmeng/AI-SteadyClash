package prefs

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use the current account with a purpose-specific entropy label, keeping
// settings distinct from DPAPI records for the system proxy lease.
func protect(data []byte, seal bool) ([]byte, error) {
	if len(data) == 0 || len(data) > maxBytes {
		return nil, errors.New("本地设置长度无效")
	}
	label := []byte("AI-SteadyClash/settings/v1")
	entropy := windows.DataBlob{Size: uint32(len(label)), Data: &label[0]}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return append([]byte(nil), buf...), nil
}
