package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Windows SDK fwpmtypes.h and fwptypes.h, 64-bit ABI only.
type guid syscall.GUID
type blob struct {
	size uint32
	data *byte
}
type value struct {
	kind uint32
	raw  uintptr
}
type condition struct {
	key   guid
	match uint32
	v     value
}
type filter struct {
	key               guid
	name, description *uint16
	flags             uint32
	provider          *guid
	data              blob
	layer, sub        guid
	weight            value
	count             uint32
	conditions        *condition
	action            uint32
	actionKey         guid
	context           [2]uint64
	reserved          *guid
	id                uint64
	effective         value
}
type engine struct {
	h    uintptr
	app  *blob
	keys [5]guid
	plan policy
}

var (
	layers    = [2]guid{{0xc38d57d1, 0x05a7, 0x4c33, [8]byte{0x90, 0x4f, 0x7f, 0xbc, 0xee, 0xe6, 0x0e, 0x82}}, {0x4a72393b, 0x319f, 0x44bc, [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4}}}
	universal = guid{0xeebecc03, 0xced4, 0x4380, [8]byte{0x81, 0x9a, 0x27, 0x34, 0x39, 0x7b, 0x2b, 0x74}}
	appID     = guid{0xd78e1e87, 0x8644, 0x4ea5, [8]byte{0x94, 0x37, 0xd8, 0x09, 0xec, 0xef, 0xc9, 0x71}}
	flagsID   = guid{0x632ce23b, 0x5167, 0x435c, [8]byte{0x86, 0xd7, 0xe9, 0x03, 0x68, 0x4a, 0xa8, 0x0c}}
	conflict  = errors.New("foreign or modified WFP filter")
)

const (
	persistent     = 1
	block          = 0x1001
	byteBlob       = 12
	matchFlagsNone = 8
	loopback       = 1
	uint32Type     = 3
)

func init() { openGuard = openWindows }
func (b *blob) bytes() []byte {
	if b == nil || b.size == 0 || b.data == nil || b.size > 131072 {
		return nil
	}
	return unsafe.Slice(b.data, b.size)
}
func windowsDir() string {
	var buf [32768]uint16
	n, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemWindowsDirectoryW").Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || n >= uintptr(len(buf)) {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}
func openWindows(path string, plan policy) (backend, error) {
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":") {
		return nil, errors.New("absolute local executable path required")
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root := windowsDir()
	if root == "" || strings.HasPrefix(strings.ToLower(path), strings.ToLower(root)+"\\") {
		return nil, errors.New("system applications excluded")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".exe") || len(filepath.VolumeName(path)) != 2 {
		return nil, errors.New("invalid application")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	own, err := os.Stat(self)
	if err != nil || os.SameFile(info, own) {
		return nil, errors.New("cannot protect the control tool")
	}
	u, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	b := &engine{plan: plan}
	if rc, _, _ := getApp.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(&b.app))); rc != 0 {
		return nil, syscall.Errno(rc)
	}
	if len(b.app.bytes()) == 0 {
		b.close()
		return nil, conflict
	}
	for i := range plan.rules {
		h := sha256.New()
		h.Write([]byte("bypass-manager/appguard/v1"))
		h.Write([]byte{byte(i)})
		if plan.scope == "application-local-proxy" {
			h.Write(b.app.bytes())
		} else {
			h.Write([]byte(plan.scope))
		}
		_ = binary.Read(bytes.NewReader(h.Sum(nil)), binary.LittleEndian, &b.keys[i])
	}
	if rc, _, _ := openEngine.Call(0, 10, 0, 0, uintptr(unsafe.Pointer(&b.h))); rc != 0 {
		b.close()
		return nil, syscall.Errno(rc)
	}
	return b, nil
}
func (b *engine) close() {
	if b.h != 0 {
		closeEngine.Call(b.h)
	}
	if b.app != nil {
		free.Call(uintptr(unsafe.Pointer(&b.app)))
	}
}
func result(rc uintptr, _ uintptr, _ error) error {
	if rc != 0 {
		return syscall.Errno(rc)
	}
	return nil
}
func (b *engine) begin() error  { return result(beginTx.Call(b.h, 0)) }
func (b *engine) commit() error { return result(commitTx.Call(b.h)) }
func (b *engine) abort()        { abortTx.Call(b.h) }
func (b *engine) remove(i int) error {
	return result(deleteFilter.Call(b.h, uintptr(unsafe.Pointer(&b.keys[i]))))
}

var remoteIP = guid{0xb235ae9a, 0x1d64, 0x49b8, [8]byte{0xa4, 0x4c, 0x5f, 0xf3, 0xd9, 0x09, 0x50, 0x45}}
var remotePort = guid{0xc35a604d, 0xd22b, 0x4e1a, [8]byte{0x91, 0xb4, 0x68, 0xf6, 0x74, 0xee, 0x67, 0x4b}}
var protocol = guid{0x3971ef2b, 0x623e, 0x4f9a, [8]byte{0x8c, 0xb1, 0x6e, 0x79, 0xb8, 0x06, 0xb9, 0xa7}}

const notEqual = 10

func (b *engine) conditions(r rule) []condition {
	cs := []condition{{flagsID, matchFlagsNone, value{uint32Type, loopback}}}
	var c condition
	switch r.field {
	case allExternal:
		return cs
	case appEquals, appDiffers:
		c = condition{appID, 0, value{byteBlob, uintptr(unsafe.Pointer(b.app))}}
		if r.field == appDiffers {
			c.match = notEqual
		}
	case addressDiffers:
		c = condition{remoteIP, notEqual, value{uint32Type, uintptr(r.expected)}}
	case portDiffers:
		c = condition{remotePort, notEqual, value{2, uintptr(r.expected)}}
	case protocolDiffers:
		c = condition{protocol, notEqual, value{1, uintptr(r.expected)}}
	default:
		panic("unknown filter condition")
	}
	return append(cs, c)
}
func (b *engine) add(i int) error {
	name, _ := syscall.UTF16PtrFromString("Bypass Manager - local proxy only")
	cs := b.conditions(b.plan.rules[i])
	f := filter{key: b.keys[i], name: name, flags: persistent, layer: layers[b.plan.rules[i].family], sub: universal, count: uint32(len(cs)), conditions: &cs[0], action: block}
	err := result(addFilter.Call(b.h, uintptr(unsafe.Pointer(&f)), 0, 0))
	runtime.KeepAlive(cs)
	runtime.KeepAlive(name)
	return err
}

// Separate layout for reading the FWP_BYTE_BLOB pointer from WFP-owned memory.
type blobCondition struct {
	key                            guid
	match, padding, kind, reserved uint32
	data                           *blob
}

func (b *engine) read(i int) (uint64, error) {
	var f *filter
	rc, _, _ := getFilter.Call(b.h, uintptr(unsafe.Pointer(&b.keys[i])), uintptr(unsafe.Pointer(&f)))
	if rc == 0x80320003 {
		return 0, nil
	}
	if rc != 0 {
		return 0, syscall.Errno(rc)
	}
	defer free.Call(uintptr(unsafe.Pointer(&f)))
	if f == nil || f.id == 0 || f.key != b.keys[i] || f.layer != layers[b.plan.rules[i].family] || f.sub != universal || f.flags != persistent || f.provider != nil || f.action != block || f.count != uint32(len(b.conditions(b.plan.rules[i]))) || f.conditions == nil {
		return 0, conflict
	}
	actual := unsafe.Slice(f.conditions, int(f.count))
	for _, want := range b.conditions(b.plan.rules[i]) {
		matched := false
		for k := range actual {
			c := &actual[k]
			if c.key != want.key || c.match != want.match || c.v.kind != want.v.kind {
				continue
			}
			if want.key == appID {
				matched = bytes.Equal((*blobCondition)(unsafe.Pointer(c)).data.bytes(), b.app.bytes())
			} else {
				switch want.v.kind {
				case 1:
					matched = uint8(c.v.raw) == uint8(want.v.raw)
				case 2:
					matched = uint16(c.v.raw) == uint16(want.v.raw)
				case uint32Type:
					matched = uint32(c.v.raw) == uint32(want.v.raw)
				}
			}
		}
		if !matched {
			return 0, conflict
		}
	}
	return f.id, nil
}

var (
	wfp          = syscall.NewLazyDLL(filepath.Join(windowsDir(), "System32", "fwpuclnt.dll"))
	getApp       = wfp.NewProc("FwpmGetAppIdFromFileName0")
	openEngine   = wfp.NewProc("FwpmEngineOpen0")
	closeEngine  = wfp.NewProc("FwpmEngineClose0")
	beginTx      = wfp.NewProc("FwpmTransactionBegin0")
	commitTx     = wfp.NewProc("FwpmTransactionCommit0")
	abortTx      = wfp.NewProc("FwpmTransactionAbort0")
	addFilter    = wfp.NewProc("FwpmFilterAdd0")
	deleteFilter = wfp.NewProc("FwpmFilterDeleteByKey0")
	getFilter    = wfp.NewProc("FwpmFilterGetByKey0")
	free         = wfp.NewProc("FwpmFreeMemory0")
)
