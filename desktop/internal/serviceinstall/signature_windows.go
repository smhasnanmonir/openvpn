//go:build windows

package serviceinstall

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modWintrust           = windows.NewLazySystemDLL("wintrust.dll")
	procWTHelperProvData  = modWintrust.NewProc("WTHelperProvDataFromStateData")
	procWTHelperGetSigner = modWintrust.NewProc("WTHelperGetProvSignerFromChain")
	procWTHelperGetCert   = modWintrust.NewProc("WTHelperGetProvCertFromChain")
)

// providerCert matches the leading fields of CRYPT_PROVIDER_CERT; only
// cbStruct and pCert are read.
type providerCert struct {
	cbStruct uint32
	pCert    *windows.CertContext
}

// pointerFromUintptr converts a pointer returned by a syscall without a
// direct uintptr-to-unsafe.Pointer conversion that go vet flags.
func pointerFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

// verifiedSignerCert returns the SHA-256 of the signer certificate when path
// has a valid Authenticode signature, or ok=false when it is unsigned or does
// not verify.
func verifiedSignerCert(path string) (certHash []byte, ok bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, false
	}
	fileInfo := windows.WinTrustFileInfo{
		Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
		FilePath: p,
	}
	data := windows.WinTrustData{
		Size:                            uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&fileInfo),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
		ProvFlags:                       windows.WTD_REVOCATION_CHECK_NONE | windows.WTD_CACHE_ONLY_URL_RETRIEVAL,
	}
	verifyErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	state := data.StateData
	defer func() {
		data.StateAction = windows.WTD_STATEACTION_CLOSE
		_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
		runtime.KeepAlive(&fileInfo)
	}()
	if verifyErr != nil || state == 0 {
		return nil, false
	}
	prov, _, _ := procWTHelperProvData.Call(uintptr(state))
	if prov == 0 {
		return nil, false
	}
	signer, _, _ := procWTHelperGetSigner.Call(prov, 0, 0, 0)
	if signer == 0 {
		return nil, false
	}
	certPtr, _, _ := procWTHelperGetCert.Call(signer, 0)
	if certPtr == 0 {
		return nil, false
	}
	pc := (*providerCert)(pointerFromUintptr(certPtr))
	if pc.pCert == nil || pc.pCert.EncodedCert == nil || pc.pCert.Length == 0 {
		return nil, false
	}
	der := unsafe.Slice(pc.pCert.EncodedCert, pc.pCert.Length)
	sum := sha256.Sum256(der)
	runtime.KeepAlive(&data)
	return sum[:], true
}

// verifySignedCopy requires the copied helper to carry the same signer
// certificate as the running executable when the running executable is validly
// signed. If the running helper is unsigned (development build), no signature
// check is possible and it is allowed.
func verifySignedCopy(copyPath, runningPath string) error {
	runnerHash, runnerSigned := verifiedSignerCert(runningPath)
	if !runnerSigned {
		return nil
	}
	copyHash, copySigned := verifiedSignerCert(copyPath)
	if !copySigned {
		return errors.New("the running helper is code-signed but the copied helper is not; refusing to install it")
	}
	if len(runnerHash) != len(copyHash) {
		return errors.New("the copied helper is signed by a different certificate than the running helper")
	}
	for i := range runnerHash {
		if runnerHash[i] != copyHash[i] {
			return errors.New("the copied helper is signed by a different certificate than the running helper")
		}
	}
	return nil
}

var _ = fmt.Sprintf
