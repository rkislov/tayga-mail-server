//go:build (linux || darwin) && (amd64 || arm64)

package auth

import (
	"bytes"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/tayga/tms/internal/config"
)

// ABI of MIT libgssapi_krb5 on 64-bit Unix. Loading lazily keeps static
// builds usable without the library when Kerberos isn't configured.
type gssBuf struct {
	size uintptr
	ptr  unsafe.Pointer
}

type gssOID struct {
	size uint32
	ptr  unsafe.Pointer
}

type credField struct{ key, value *byte }

type credStore struct {
	count   uint32
	entries *credField
}

type apiGSS struct {
	library                  uintptr
	importName               func(*uint32, *gssBuf, *gssOID, *uintptr) uint32
	acquire                  func(*uint32, uintptr, uint32, uintptr, int32, *credStore, *uintptr, uintptr, uintptr) uint32
	accept                   func(*uint32, *uintptr, uintptr, *gssBuf, uintptr, *uintptr, **gssOID, *gssBuf, *uint32, uintptr, uintptr) uint32
	display                  func(*uint32, uintptr, *gssBuf, uintptr) uint32
	releaseName, releaseCred func(*uint32, *uintptr) uint32
	releaseBuffer            func(*uint32, *gssBuf) uint32
	destroy                  func(*uint32, *uintptr, uintptr) uint32
	protect                  func(*uint32, uintptr, int32, uint32, *gssBuf, uintptr, *gssBuf) uint32
	unprotect                func(*uint32, uintptr, *gssBuf, *gssBuf, uintptr, uintptr) uint32
}

var nativeGSS = sync.OnceValue(func() *apiGSS {
	paths := []string{"/usr/lib/x86_64-linux-gnu/libgssapi_krb5.so.2", "/usr/lib/aarch64-linux-gnu/libgssapi_krb5.so.2", "/usr/lib64/libgssapi_krb5.so.2", "/usr/lib/libgssapi_krb5.so.2"}
	if runtime.GOOS == "darwin" {
		paths = []string{"/opt/homebrew/opt/krb5/lib/libgssapi_krb5.dylib", "/usr/local/opt/krb5/lib/libgssapi_krb5.dylib"}
	}
	for _, path := range paths {
		handle, e := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if e != nil {
			continue
		}
		a := &apiGSS{library: handle}
		for name, ptr := range map[string]any{"import_name": &a.importName, "acquire_cred_from": &a.acquire, "accept_sec_context": &a.accept, "display_name": &a.display, "release_name": &a.releaseName, "release_cred": &a.releaseCred, "release_buffer": &a.releaseBuffer, "delete_sec_context": &a.destroy, "wrap": &a.protect, "unwrap": &a.unprotect} {
			f, err := purego.Dlsym(handle, "gss_"+name)
			if err != nil {
				_ = purego.Dlclose(handle)
				return nil
			}
			purego.RegisterFunc(ptr, f)
		}
		return a
	}
	return nil
})

type gssContext struct {
	a      *apiGSS
	handle uintptr
}

func (g *gssContext) close() {
	if g.handle != 0 {
		var m uint32
		g.a.destroy(&m, &g.handle, 0)
	}
}

func buffer(b []byte) gssBuf { return gssBuf{uintptr(len(b)), unsafe.Pointer(unsafe.SliceData(b))} }

func (b gssBuf) copy() []byte {
	if b.ptr == nil || b.size > 256<<10 {
		return nil
	}
	return bytes.Clone(unsafe.Slice((*byte)(b.ptr), b.size))
}

func (g *gssContext) wrap(b []byte) ([]byte, error) { return g.process(b, true) }

func (g *gssContext) unwrap(b []byte) ([]byte, error) { return g.process(b, false) }

func (g *gssContext) process(b []byte, wrap bool) ([]byte, error) {
	var m, rc uint32
	in := buffer(b)
	var out gssBuf
	defer g.a.releaseBuffer(&m, &out)
	if wrap {
		rc = g.a.protect(&m, g.handle, 0, 0, &in, 0, &out)
	} else {
		rc = g.a.unprotect(&m, g.handle, &in, &out, 0, 0)
	}
	runtime.KeepAlive(b)
	if rc != 0 || out.size == 0 {
		return nil, ErrInvalidCredentials
	}
	return out.copy(), nil
}

func acceptGSS(p config.CorporateDomain, service string, token []byte) (securityContext, string, []byte, error) {
	a := nativeGSS()
	if a == nil || len(token) == 0 || p.Keytab == "" || p.Host == "" || p.Realm == "" || strings.ContainsRune(p.Keytab, 0) {
		return nil, "", nil, ErrUnsupportedSource
	}
	fail := func() (securityContext, string, []byte, error) { return nil, "", nil, ErrInvalidCredentials }
	var m, flags uint32
	var target, cred, client uintptr
	var display, reply gssBuf
	var mech *gssOID
	// 1.2.840.113554.1.2.2 (krb5) and .1 (Kerberos principal).
	oid := []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 1, 2, 2, 1}
	principal := buffer([]byte(service + "/" + p.Host + "@" + p.Realm))
	if a.importName(&m, &principal, &gssOID{10, unsafe.Pointer(&oid[0])}, &target) != 0 {
		return fail()
	}
	defer a.releaseName(&m, &target)
	key, path := []byte("keytab\x00"), []byte(p.Keytab+"\x00")
	store := credStore{1, &credField{&key[0], &path[0]}}
	if a.acquire(&m, target, 0, 0, 2, &store, &cred, 0, 0) != 0 {
		return fail()
	}
	defer a.releaseCred(&m, &cred)
	sc := &gssContext{a: a}
	in := buffer(token)
	rc := a.accept(&m, &sc.handle, cred, &in, 0, &client, &mech, &reply, &flags, 0, 0)
	runtime.KeepAlive(token)
	runtime.KeepAlive(store)
	if client != 0 {
		defer a.releaseName(&m, &client)
	}
	defer a.releaseBuffer(&m, &reply)
	if rc != 0 || client == 0 || mech == nil || mech.ptr == nil || mech.size != 9 || !bytes.Equal(unsafe.Slice((*byte)(mech.ptr), 9), oid[:9]) || flags&32 == 0 || flags&64 != 0 {
		sc.close()
		return fail()
	}
	defer a.releaseBuffer(&m, &display)
	if a.display(&m, client, &display, 0) != 0 {
		sc.close()
		return fail()
	}
	return sc, string(display.copy()), reply.copy(), nil
}
