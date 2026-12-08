//go:build windows

package selfupdate

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cmsgSignerInfoParam    = 6
	certX500NameStr        = 3
	certNameStrReverseFlag = 0x02000000
	winLongPathThreshold   = 248
)

var (
	modCrypt32           = windows.NewLazySystemDLL("crypt32.dll")
	procCryptMsgGetParam = modCrypt32.NewProc("CryptMsgGetParam")
	procCryptMsgClose    = modCrypt32.NewProc("CryptMsgClose")
	procCertNameToStrW   = modCrypt32.NewProc("CertNameToStrW")
)

// cmsgSignerInfoHeader matches the leading fields of Win32 CMSG_SIGNER_INFO
// (wincrypt.h) used to locate the primary leaf code-signing certificate in the
// embedded PKCS#7 store.
type cmsgSignerInfoHeader struct {
	Version      uint32
	Issuer       windows.CertNameBlob
	SerialNumber windows.CryptIntegerBlob
}

// VerifyBinarySignature verifies the Windows Authenticode signature on path via
// WinVerifyTrust (wintrust.dll) and checks that the primary signer certificate
// subject contains expectedSubject (literal case-insensitive substring match).
//
// When expectedSubject is empty (the default for dev, community, and test builds),
// VerifyBinarySignature is a no-op and returns nil.
func VerifyBinarySignature(path, expectedSubject string) error {
	expected := strings.TrimSpace(expectedSubject)
	if expected == "" {
		return nil
	}

	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return fmt.Errorf("数字签名校验失败：文件路径为空")
	}
	info, err := os.Stat(cleanPath)
	if err != nil {
		return fmt.Errorf("数字签名校验失败：无法访问文件：%w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("数字签名校验失败：目标路径为目录")
	}

	pathPtr, err := windows.UTF16PtrFromString(fixLongWinPath(cleanPath))
	if err != nil {
		return fmt.Errorf("数字签名校验失败：非法文件路径：%w", err)
	}

	fileInfo := windows.WinTrustFileInfo{
		Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
		FilePath: pathPtr,
	}
	trustData := windows.WinTrustData{
		Size:                            uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&fileInfo),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
		ProvFlags:                       windows.WTD_SAFER_FLAG | windows.WTD_DISABLE_MD2_MD4,
		UIContext:                       windows.WTD_UICONTEXT_EXECUTE,
	}
	actionID := windows.WINTRUST_ACTION_GENERIC_VERIFY_V2
	invalidHWND := ^windows.HWND(0)

	verifyErr := windows.WinVerifyTrustEx(invalidHWND, &actionID, &trustData)
	closeData := trustData
	closeData.StateAction = windows.WTD_STATEACTION_CLOSE
	_ = windows.WinVerifyTrustEx(invalidHWND, &actionID, &closeData)
	if verifyErr != nil {
		return fmt.Errorf("Authenticode 数字签名验证未通过：%w", verifyErr)
	}

	subjects, err := queryEmbeddedPrimarySignerSubjects(pathPtr)
	if err != nil {
		return err
	}
	if !matchSignerSubject(subjects, expected) {
		actual := "<unknown>"
		if len(subjects) > 0 && subjects[0] != "" {
			actual = subjects[0]
		}
		return fmt.Errorf("签名证书主题不匹配：实际 %q，期望包含 %q", actual, expected)
	}
	return nil
}

func queryEmbeddedPrimarySignerSubjects(pathPtr *uint16) ([]string, error) {
	var (
		encoding    uint32
		contentType uint32
		formatType  uint32
		certStore   windows.Handle
		cryptMsg    windows.Handle
	)
	if err := windows.CryptQueryObject(
		windows.CERT_QUERY_OBJECT_FILE,
		unsafe.Pointer(pathPtr),
		windows.CERT_QUERY_CONTENT_FLAG_PKCS7_SIGNED_EMBED,
		windows.CERT_QUERY_FORMAT_FLAG_BINARY,
		0,
		&encoding,
		&contentType,
		&formatType,
		&certStore,
		&cryptMsg,
		nil,
	); err != nil {
		return nil, fmt.Errorf("读取内嵌签名证书失败：%w", err)
	}
	if cryptMsg != 0 {
		defer procCryptMsgClose.Call(uintptr(cryptMsg))
	}
	if certStore != 0 {
		defer windows.CertCloseStore(certStore, 0)
	}
	if cryptMsg == 0 || certStore == 0 {
		return nil, fmt.Errorf("未找到内嵌 PKCS#7 签名数据")
	}

	var signerInfoSize uint32
	r1, _, callErr := procCryptMsgGetParam.Call(
		uintptr(cryptMsg),
		cmsgSignerInfoParam,
		0,
		0,
		uintptr(unsafe.Pointer(&signerInfoSize)),
	)
	if r1 == 0 || signerInfoSize < uint32(unsafe.Sizeof(cmsgSignerInfoHeader{})) {
		return nil, fmt.Errorf("查询签名者信息长度失败：%w", callErr)
	}

	signerBuf := make([]byte, signerInfoSize)
	r1, _, callErr = procCryptMsgGetParam.Call(
		uintptr(cryptMsg),
		cmsgSignerInfoParam,
		0,
		uintptr(unsafe.Pointer(&signerBuf[0])),
		uintptr(unsafe.Pointer(&signerInfoSize)),
	)
	if r1 == 0 {
		return nil, fmt.Errorf("读取签名者信息失败：%w", callErr)
	}

	hdr := (*cmsgSignerInfoHeader)(unsafe.Pointer(&signerBuf[0]))
	var lookupInfo windows.CertInfo
	lookupInfo.Issuer = hdr.Issuer
	lookupInfo.SerialNumber = hdr.SerialNumber

	certCtx, err := windows.CertFindCertificateInStore(
		certStore,
		windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING,
		0,
		windows.CERT_FIND_SUBJECT_CERT,
		unsafe.Pointer(&lookupInfo),
		nil,
	)
	runtime.KeepAlive(signerBuf)
	if err != nil || certCtx == nil {
		return nil, fmt.Errorf("在签名证书库中未找到主签名者证书：%w", err)
	}
	defer windows.CertFreeCertificateContext(certCtx)

	return extractCertContextSubjects(certCtx)
}

func extractCertContextSubjects(certCtx *windows.CertContext) ([]string, error) {
	if certCtx == nil {
		return nil, fmt.Errorf("签名证书上下文为空")
	}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, existing := range out {
			if existing == s {
				return
			}
		}
		out = append(out, s)
	}

	// 1. Exact Win32 X.500 reversed DN format matching PowerShell/.NET SignerCertificate.Subject.
	if certCtx.CertInfo != nil {
		if x500 := formatCertNameBlobX500(&certCtx.CertInfo.Subject); x500 != "" {
			add(x500)
		}
	}

	// 2. Go stdlib x509 Subject DN & CommonName.
	if certCtx.EncodedCert != nil && certCtx.Length > 0 {
		der := unsafe.Slice(certCtx.EncodedCert, int(certCtx.Length))
		if parsed, err := x509.ParseCertificate(der); err == nil {
			add(parsed.Subject.String())
			add(parsed.Subject.CommonName)
		}
	}

	// 3. Win32 simple display name fallback.
	if chars := windows.CertGetNameString(certCtx, windows.CERT_NAME_SIMPLE_DISPLAY_TYPE, 0, nil, nil, 0); chars > 1 {
		buf := make([]uint16, chars)
		written := windows.CertGetNameString(certCtx, windows.CERT_NAME_SIMPLE_DISPLAY_TYPE, 0, nil, &buf[0], chars)
		if written > 1 {
			add(windows.UTF16ToString(buf))
		}
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("无法提取签名者证书主题名称")
	}
	return out, nil
}

func formatCertNameBlobX500(blob *windows.CertNameBlob) string {
	if blob == nil || blob.Data == nil || blob.Size == 0 {
		return ""
	}
	flags := uintptr(certX500NameStr | certNameStrReverseFlag)
	n, _, _ := procCertNameToStrW.Call(
		uintptr(windows.X509_ASN_ENCODING),
		uintptr(unsafe.Pointer(blob)),
		flags,
		0,
		0,
	)
	if n <= 1 {
		return ""
	}
	buf := make([]uint16, n)
	n2, _, _ := procCertNameToStrW.Call(
		uintptr(windows.X509_ASN_ENCODING),
		uintptr(unsafe.Pointer(blob)),
		flags,
		uintptr(unsafe.Pointer(&buf[0])),
		n,
	)
	if n2 <= 1 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func matchSignerSubject(subjects []string, expected string) bool {
	needle := strings.ToLower(strings.TrimSpace(expected))
	if needle == "" {
		return true
	}
	for _, subj := range subjects {
		if strings.Contains(strings.ToLower(subj), needle) {
			return true
		}
	}
	return false
}

func isTransientLockErr(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case windows.ERROR_ACCESS_DENIED,
			windows.ERROR_SHARING_VIOLATION,
			windows.ERROR_LOCK_VIOLATION,
			windows.ERROR_DIR_NOT_EMPTY,
			windows.ERROR_DELETE_PENDING,
			windows.ERROR_USER_MAPPED_FILE:
			return true
		}
	}
	return false
}

func toExtendedWinPath(path string) string {
	if path == "" || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	} else {
		abs = filepath.Clean(abs)
	}
	if strings.HasPrefix(abs, `\\?\`) || strings.HasPrefix(abs, `\\.\`) {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(abs, `\\`)
	}
	if len(abs) >= 2 && abs[1] == ':' {
		return `\\?\` + abs
	}
	return abs
}

func fixLongWinPath(path string) string {
	if path == "" || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	clean := filepath.Clean(path)
	if len(path) >= winLongPathThreshold || len(clean) >= winLongPathThreshold {
		return toExtendedWinPath(clean)
	}
	if !filepath.IsAbs(clean) {
		if abs, err := filepath.Abs(clean); err == nil && len(abs) >= winLongPathThreshold {
			return toExtendedWinPath(abs)
		}
	}
	return path
}

func clearReadOnlyAttr(pathPtr *uint16) {
	attrs, err := windows.GetFileAttributes(pathPtr)
	if err != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
		return
	}
	if (attrs & windows.FILE_ATTRIBUTE_READONLY) != 0 {
		newAttrs := attrs &^ windows.FILE_ATTRIBUTE_READONLY
		if newAttrs == 0 {
			newAttrs = windows.FILE_ATTRIBUTE_NORMAL
		}
		_ = windows.SetFileAttributes(pathPtr, newAttrs)
	}
}

func replaceFileAtomic(source, target string) error {
	s, err := windows.UTF16PtrFromString(fixLongWinPath(source))
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(fixLongWinPath(target))
	if err != nil {
		return err
	}
	return retryFileOp(func() error {
		clearReadOnlyAttr(t)
		return windows.MoveFileEx(s, t, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	})
}
