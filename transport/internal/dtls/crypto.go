package dtls

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"hash"
	"math/big"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	suiteECDHEECDSAAES128GCM  uint16 = 0xc02b
	suiteECDHERSAAES128GCM    uint16 = 0xc02f
	suiteECDHEECDSAAES256CBC  uint16 = 0xc00a
	suiteECDHERSAAES256CBC    uint16 = 0xc014
	suiteECDHEECDSAChaCha20   uint16 = 0xcca9
	cipherGCM                        = 1
	cipherCBC                        = 2
	cipherChaCha                     = 3
	gcmTagLength                     = 16
	gcmExplicitNonceLength           = 8
	recordHeaderLength               = 13
	verifyDataLength                 = 12
	masterSecretLength               = 48
	namedCurveP256            uint16 = 0x0017
	namedCurveP384            uint16 = 0x0018
	namedCurveX25519          uint16 = 0x001d
	signatureECDSASHA256      uint16 = 0x0403
	signatureECDSASHA384      uint16 = 0x0503
	signatureECDSASHA512      uint16 = 0x0603
	signatureRSAPKCS1SHA256   uint16 = 0x0401
	signatureRSAPKCS1SHA384   uint16 = 0x0501
	signatureRSAPKCS1SHA512   uint16 = 0x0601
	signatureEd25519          uint16 = 0x0807
	signatureRSAPSSRSAESHA256 uint16 = 0x0804
	signatureRSAPSSRSAESHA384 uint16 = 0x0805
	signatureRSAPSSRSAESHA512 uint16 = 0x0806
)

var (
	errInvalidMAC          = errors.New("invalid mac")
	errNotEnoughRoom       = errors.New("buffer not long enough to contain nonce")
	errInvalidSignature    = errors.New("key signature verification failed")
	errUnsupportedKey      = errors.New("certificate public key is not supported")
	errNoCertificate       = errors.New("no certificate provided")
	errNoSignatureScheme   = errors.New("no available signature schemes")
	errInvalidCipherSuite  = errors.New("invalid or unknown cipher suite")
	errInvalidNamedCurve   = errors.New("invalid named curve")
	errInvalidPadding      = errors.New("invalid padding")
	errCiphertextTooShort  = errors.New("ciphertext too short")
	errInvalidPublicKey    = errors.New("invalid public key")
	errUnsupportedSigAlgo  = errors.New("unsupported signature algorithm")
	errFinishedVerify      = errors.New("verify data mismatch")
	errHandshakeOutOfOrder = errors.New("handshake message unexpected")
)

type suite struct {
	id     uint16
	ecdsa  bool
	kind   int
	keyLen int
	ivLen  int
	macLen int
}

var clientSuites = []suite{
	{id: suiteECDHEECDSAAES128GCM, ecdsa: true, kind: cipherGCM, keyLen: 16, ivLen: 4},
	{id: suiteECDHEECDSAAES256CBC, ecdsa: true, kind: cipherCBC, keyLen: 32, ivLen: 16, macLen: 20},
	{id: suiteECDHERSAAES128GCM, kind: cipherGCM, keyLen: 16, ivLen: 4},
	{id: suiteECDHERSAAES256CBC, kind: cipherCBC, keyLen: 32, ivLen: 16, macLen: 20},
	{id: suiteECDHEECDSAChaCha20, ecdsa: true, kind: cipherChaCha, keyLen: 32, ivLen: 12},
}

func suiteByID(id uint16) (suite, bool) {
	for _, s := range clientSuites {
		if s.id == id {
			return s, true
		}
	}
	return suite{}, false
}

var defaultSignatureSchemes = []uint16{
	signatureECDSASHA256,
	signatureECDSASHA384,
	signatureECDSASHA512,
	signatureRSAPKCS1SHA256,
	signatureRSAPKCS1SHA384,
	signatureRSAPKCS1SHA512,
	signatureEd25519,
}

var defaultCurves = []uint16{namedCurveP256, namedCurveX25519, namedCurveP384}

type Certificate struct {
	DER [][]byte
	Key *ecdsa.PrivateKey
}

func GenerateSelfSigned(names ...string) (Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 63))
	if err != nil {
		return Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "rcgen self signed cert"},
		NotBefore:    time.Date(1975, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(4096, 1, 1, 0, 0, 0, 0, time.UTC),
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return Certificate{}, err
	}
	return Certificate{DER: [][]byte{der}, Key: key}, nil
}

func pHash(secret, seed []byte, n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	mac := hmac.New(sha256.New, secret)
	mac.Write(seed)
	a := mac.Sum(nil)
	for len(out) < n {
		mac.Reset()
		mac.Write(a)
		mac.Write(seed)
		out = mac.Sum(out)
		mac.Reset()
		mac.Write(a)
		a = mac.Sum(nil)
	}
	return out[:n]
}

func prf(secret []byte, label string, seed []byte, n int) []byte {
	s := make([]byte, 0, len(label)+len(seed))
	s = append(s, label...)
	s = append(s, seed...)
	return pHash(secret, s, n)
}

func hashForScheme(scheme uint16) (crypto.Hash, bool) {
	switch scheme {
	case signatureECDSASHA256, signatureRSAPKCS1SHA256, signatureRSAPSSRSAESHA256:
		return crypto.SHA256, true
	case signatureECDSASHA384, signatureRSAPKCS1SHA384, signatureRSAPSSRSAESHA384:
		return crypto.SHA384, true
	case signatureECDSASHA512, signatureRSAPKCS1SHA512, signatureRSAPSSRSAESHA512:
		return crypto.SHA512, true
	case signatureEd25519:
		return 0, true
	}
	return 0, false
}

func newHash(h crypto.Hash) hash.Hash {
	switch h {
	case crypto.SHA384:
		return sha512.New384()
	case crypto.SHA512:
		return sha512.New()
	default:
		return sha256.New()
	}
}

func digest(h crypto.Hash, msg []byte) []byte {
	d := newHash(h)
	d.Write(msg)
	return d.Sum(nil)
}

func isECDSAScheme(s uint16) bool {
	return s == signatureECDSASHA256 || s == signatureECDSASHA384 || s == signatureECDSASHA512
}

func signMessage(key *ecdsa.PrivateKey, scheme uint16, msg []byte) ([]byte, error) {
	h, ok := hashForScheme(scheme)
	if !ok || !isECDSAScheme(scheme) {
		return nil, errNoSignatureScheme
	}
	return ecdsa.SignASN1(rand.Reader, key, digest(h, msg))
}

func verifySignature(cert *x509.Certificate, scheme uint16, msg, sig []byte) error {
	h, ok := hashForScheme(scheme)
	if !ok {
		return errUnsupportedSigAlgo
	}
	switch pub := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if !isECDSAScheme(scheme) {
			return errInvalidSignature
		}
		if !ecdsa.VerifyASN1(pub, digest(h, msg), sig) {
			return errInvalidSignature
		}
		return nil
	case *rsa.PublicKey:
		switch scheme {
		case signatureRSAPKCS1SHA256, signatureRSAPKCS1SHA384, signatureRSAPKCS1SHA512:
			if rsa.VerifyPKCS1v15(pub, h, digest(h, msg), sig) != nil {
				return errInvalidSignature
			}
			return nil
		case signatureRSAPSSRSAESHA256, signatureRSAPSSRSAESHA384, signatureRSAPSSRSAESHA512:
			if rsa.VerifyPSS(pub, h, digest(h, msg), sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) != nil {
				return errInvalidSignature
			}
			return nil
		}
		return errInvalidSignature
	case ed25519.PublicKey:
		if scheme != signatureEd25519 || !ed25519.Verify(pub, msg, sig) {
			return errInvalidSignature
		}
		return nil
	}
	return errUnsupportedKey
}

type recordCipher struct {
	kind   int
	aead   cipher.AEAD
	iv     []byte
	block  cipher.Block
	macKey []byte
}

func newRecordCipher(s suite, key, iv, macKey []byte) (*recordCipher, error) {
	rc := &recordCipher{kind: s.kind, iv: append([]byte(nil), iv...), macKey: append([]byte(nil), macKey...)}
	switch s.kind {
	case cipherGCM:
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		rc.aead = aead
	case cipherCBC:
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		rc.block = block
	case cipherChaCha:
		aead, err := chacha20poly1305.New(key)
		if err != nil {
			return nil, err
		}
		rc.aead = aead
	default:
		return nil, errInvalidCipherSuite
	}
	return rc, nil
}

func additionalData(epoch uint16, seq uint64, typ uint8, version uint16, length int) []byte {
	ad := make([]byte, 13)
	binary.BigEndian.PutUint64(ad[0:], seq)
	binary.BigEndian.PutUint16(ad[0:], epoch)
	ad[8] = typ
	binary.BigEndian.PutUint16(ad[9:], version)
	binary.BigEndian.PutUint16(ad[11:], uint16(length))
	return ad
}

func (rc *recordCipher) chachaNonce(epoch uint16, seq uint64) []byte {
	nonce := append([]byte(nil), rc.iv...)
	var es [8]byte
	binary.BigEndian.PutUint64(es[:], seq)
	binary.BigEndian.PutUint16(es[:], epoch)
	for i := 0; i < 8; i++ {
		nonce[4+i] ^= es[i]
	}
	return nonce
}

func (rc *recordCipher) seal(epoch uint16, seq uint64, typ uint8, version uint16, plaintext []byte) ([]byte, error) {
	ad := additionalData(epoch, seq, typ, version, len(plaintext))
	switch rc.kind {
	case cipherGCM:
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, rc.iv...)
		nonce = append(nonce, ad[:8]...)
		out := append([]byte(nil), ad[:8]...)
		return rc.aead.Seal(out, nonce, plaintext, ad), nil
	case cipherChaCha:
		return rc.aead.Seal(nil, rc.chachaNonce(epoch, seq), plaintext, ad), nil
	case cipherCBC:
		mac := hmac.New(sha1.New, rc.macKey)
		mac.Write(ad)
		mac.Write(plaintext)
		body := append(append([]byte(nil), plaintext...), mac.Sum(nil)...)
		bs := rc.block.BlockSize()
		padLen := bs - (len(body)+1)%bs
		for i := 0; i <= padLen; i++ {
			body = append(body, byte(padLen))
		}
		iv := make([]byte, bs)
		if _, err := rand.Read(iv); err != nil {
			return nil, err
		}
		out := make([]byte, bs+len(body))
		copy(out, iv)
		cipher.NewCBCEncrypter(rc.block, iv).CryptBlocks(out[bs:], body)
		return out, nil
	}
	return nil, errInvalidCipherSuite
}

func (rc *recordCipher) open(epoch uint16, seq uint64, typ uint8, version uint16, payload []byte) ([]byte, error) {
	switch rc.kind {
	case cipherGCM:
		if len(payload) <= gcmExplicitNonceLength+gcmTagLength {
			return nil, errNotEnoughRoom
		}
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, rc.iv...)
		nonce = append(nonce, payload[:gcmExplicitNonceLength]...)
		ct := payload[gcmExplicitNonceLength:]
		ad := additionalData(epoch, seq, typ, version, len(ct)-gcmTagLength)
		return rc.aead.Open(nil, nonce, ct, ad)
	case cipherChaCha:
		if len(payload) < gcmTagLength {
			return nil, errNotEnoughRoom
		}
		ad := additionalData(epoch, seq, typ, version, len(payload)-gcmTagLength)
		return rc.aead.Open(nil, rc.chachaNonce(epoch, seq), payload, ad)
	case cipherCBC:
		bs := rc.block.BlockSize()
		macLen := sha1.Size
		if len(payload) < bs+macLen+1 || (len(payload)-bs)%bs != 0 {
			return nil, errCiphertextTooShort
		}
		body := make([]byte, len(payload)-bs)
		cipher.NewCBCDecrypter(rc.block, payload[:bs]).CryptBlocks(body, payload[bs:])
		padLen := int(body[len(body)-1])
		if padLen+1+macLen > len(body) {
			return nil, errInvalidPadding
		}
		for _, b := range body[len(body)-1-padLen:] {
			if int(b) != padLen {
				return nil, errInvalidPadding
			}
		}
		body = body[:len(body)-1-padLen]
		plain := body[:len(body)-macLen]
		mac := hmac.New(sha1.New, rc.macKey)
		mac.Write(additionalData(epoch, seq, typ, version, len(plain)))
		mac.Write(plain)
		if subtle.ConstantTimeCompare(mac.Sum(nil), body[len(body)-macLen:]) != 1 {
			return nil, errInvalidMAC
		}
		return plain, nil
	}
	return nil, errInvalidCipherSuite
}
