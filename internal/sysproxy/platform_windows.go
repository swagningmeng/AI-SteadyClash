package sysproxy

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type winInet struct{}

func acquire() (backend, func(), error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, err
	}
	// Existence is the lock. No thread ownership or abandoned-mutex wait.
	name, err := windows.UTF16PtrFromString(`Global\AI-SteadyClash-Proxy-` + user.User.Sid.String())
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return nil, nil, fmt.Errorf("cannot acquire exclusive system proxy lease: %w", err)
	}
	return winInet{}, func() { windows.CloseHandle(h) }, nil
}

// A machine-wide policy would make a per-user rollback unsafe.
func checkPolicy() error {
	const key = `Software\Policies\Microsoft\Windows\CurrentVersion\Internet Settings`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	value, _, err := k.GetIntegerValue("ProxySettingsPerUser")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if value != 1 {
		return errors.New("Windows policy requires machine-wide proxy settings")
	}
	return nil
}

var (
	wininetDLL = windows.NewLazySystemDLL("wininet.dll")
	queryOpt   = wininetDLL.NewProc("InternetQueryOptionW")
	setOpt     = wininetDLL.NewProc("InternetSetOptionW")
	globalFree = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// INTERNET_PER_CONN_OPTIONW's union holds a DWORD, LPWSTR, or FILETIME.
// uint64 has the required pointer alignment and eight-byte size on Windows.
type option struct {
	id    uint32
	value uint64
}

type optionList struct {
	size          uint32
	connection    *uint16 // nil selects LAN/default settings
	count, failed uint32
	options       *option
}

const (
	perConnection   = 75
	flags           = 1
	server          = 2
	exceptions      = 3
	flagsUI         = 10
	settingsChanged = 39
	refresh         = 37
)

func list(o *[3]option) optionList {
	return optionList{size: uint32(unsafe.Sizeof(optionList{})), count: uint32(len(o)), options: &o[0]}
}

// InternetQueryOption allocates string values with GlobalAlloc.
func (o option) takeString() string {
	p := *(**uint16)(unsafe.Pointer(&o.value))
	if p == nil {
		return ""
	}
	defer globalFree.Call(uintptr(unsafe.Pointer(p)))
	return windows.UTF16PtrToString(p)
}

func (winInet) read() (settings, error) {
	if err := checkPolicy(); err != nil {
		return settings{}, err
	}
	o := [3]option{{id: flagsUI}, {id: server}, {id: exceptions}}
	l := list(&o)
	size := l.size
	ok, _, err := queryOpt.Call(0, perConnection, uintptr(unsafe.Pointer(&l)), uintptr(unsafe.Pointer(&size)))
	s := settings{uint32(o[0].value), o[1].takeString(), o[2].takeString()}
	if ok == 0 {
		return settings{}, fmt.Errorf("read WinINet proxy: %w", err)
	}
	return s, nil
}

func (winInet) write(s settings) error {
	if err := checkPolicy(); err != nil {
		return err
	}
	host, err := windows.UTF16PtrFromString(s.Server)
	if err != nil {
		return err
	}
	skip, err := windows.UTF16PtrFromString(s.Bypass)
	if err != nil {
		return err
	}
	// Keep the UTF-16 buffers stable while the union contains raw addresses.
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(host)
	pin.Pin(skip)
	o := [3]option{
		{flags, uint64(s.Flags)},
		{server, uint64(uintptr(unsafe.Pointer(host)))},
		{exceptions, uint64(uintptr(unsafe.Pointer(skip)))},
	}
	l := list(&o)
	ok, _, e := setOpt.Call(0, perConnection, uintptr(unsafe.Pointer(&l)), uintptr(l.size))
	if ok == 0 {
		return fmt.Errorf("set WinINet proxy (option %d): %w", l.failed, e)
	}
	return nil
}

func (winInet) notify() error {
	var result error
	for _, id := range []uintptr{settingsChanged, refresh} {
		if ok, _, err := setOpt.Call(0, id, 0, 0); ok == 0 {
			result = errors.Join(result, fmt.Errorf("WinINet notification %d: %w", id, err))
		}
	}
	return result
}

// A prior server may contain credentials. Use current-user DPAPI without UI.
func (winInet) seal(data []byte) ([]byte, error) { return protect(data, true) }
func (winInet) open(data []byte) ([]byte, error) { return protect(data, false) }

func protect(data []byte, seal bool) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("protect or read system proxy record: %w", err)
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
