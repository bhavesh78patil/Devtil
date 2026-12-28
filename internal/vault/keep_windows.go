package vault

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var system keeper = protection{}

// protection encrypts the key for the signed-in Windows account; the result is
// kept in vault.json.
type protection struct{}

func (protection) name() string     { return "Windows data protection" }
func (protection) available() error { return nil }

func blob(b []byte) *windows.DataBlob {
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func take(b windows.DataBlob) []byte {
	out := append([]byte{}, unsafe.Slice(b.Data, b.Size)...)
	windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return out
}

func (protection) put(id string, key []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(key), nil, blob([]byte("devtil:"+id)), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(out), nil
}

func (protection) get(id string, wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 {
		return nil, errors.New("the key is missing from vault.json")
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(wrapped), nil, blob([]byte("devtil:"+id)), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(out), nil
}

func (protection) del(string) error { return nil }
