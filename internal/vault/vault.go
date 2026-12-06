// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

// Package vault encrypts recordings at rest with a post-quantum hybrid
// public key (decision note 0008): HPKE (RFC 9180) with ML-KEM-1024 + ECDH
// P-384, HKDF-SHA384 and AES-256-GCM. Writing needs only the public key;
// reading needs the private key.
//
// A session folder holds session.key.enc, which carries a random session
// nonce in the clear and, encrypted, a naming key for blob file names.
// Part files are written one record (frame) at a time; blobs are sealed
// one per file.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Suite is the only algorithm suite in format version 1.
const Suite uint16 = 1

const (
	sessionMagic = "PANSOPHICAL-SESSION-1\n"
	partMagic    = "PANSOPHICAL-ENC-1\n"
	blobInfo     = "PANSOPHICAL-BLOB-1\n"
	frameKeyCtx  = "pansophical part frames"

	privPEMType = "PANSOPHICAL RECORDING PRIVATE KEY"
	pubPEMType  = "PANSOPHICAL RECORDING PUBLIC KEY"

	nonceSize     = 16
	namingKeySize = 32
	// MaxFrame bounds one encrypted record, so a damaged length cannot make
	// a reader allocate without limit.
	MaxFrame = 64 << 20
)

// ErrWrongKey means the data was encrypted to another recording key.
var ErrWrongKey = errors.New("encrypted with another recording key")

func kem() hpke.KEM   { return hpke.MLKEM1024P384() }
func kdf() hpke.KDF   { return hpke.HKDFSHA384() }
func aead() hpke.AEAD { return hpke.AES256GCM() }

// PublicKey encrypts recordings.
type PublicKey struct{ k hpke.PublicKey }

// PrivateKey decrypts recordings.
type PrivateKey struct{ k hpke.PrivateKey }

// Generate creates a new recording key pair.
func Generate() (*PrivateKey, error) {
	k, err := kem().GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate recording key: %w", err)
	}
	return &PrivateKey{k: k}, nil
}

// Public returns the encrypting half.
func (k *PrivateKey) Public() *PublicKey { return &PublicKey{k: k.k.PublicKey()} }

// KeyID names the key: "mlkem1024p384:" + hex of the first 16 bytes of
// SHA-256 over the serialized public key.
func (k *PublicKey) KeyID() string {
	sum := sha256.Sum256(k.k.Bytes())
	return "mlkem1024p384:" + hex.EncodeToString(sum[:16])
}

// MarshalPEM encodes the public key.
func (k *PublicKey) MarshalPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: pubPEMType, Bytes: k.k.Bytes()})
}

// MarshalPEM encodes the private key (RFC 9180 SerializePrivateKey).
func (k *PrivateKey) MarshalPEM() ([]byte, error) {
	b, err := k.k.Bytes()
	if err != nil {
		return nil, fmt.Errorf("serialize recording key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: privPEMType, Bytes: b}), nil
}

func onePEM(b []byte, typ string) ([]byte, error) {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != typ || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("not a PEM %q file", typ)
	}
	return block.Bytes, nil
}

// ParsePublicKeyPEM decodes a recording public key.
func ParsePublicKeyPEM(b []byte) (*PublicKey, error) {
	der, err := onePEM(b, pubPEMType)
	if err != nil {
		return nil, err
	}
	k, err := kem().NewPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("recording public key: %w", err)
	}
	return &PublicKey{k: k}, nil
}

// ParsePrivateKeyPEM decodes a recording private key.
func ParsePrivateKeyPEM(b []byte) (*PrivateKey, error) {
	der, err := onePEM(b, privPEMType)
	if err != nil {
		return nil, err
	}
	k, err := kem().NewPrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("recording private key: %w", err)
	}
	return &PrivateKey{k: k}, nil
}

// ReadPublicKeyFile loads a recording public key.
func ReadPublicKeyFile(path string) (*PublicKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path chosen by the user
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePublicKeyPEM(b)
}

// ReadPrivateKeyFile loads a recording private key.
func ReadPrivateKeyFile(path string) (*PrivateKey, error) {
	b, err := os.ReadFile(path) //nolint:gosec // path chosen by the user
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParsePrivateKeyPEM(b)
}

// WriteKeyPair writes the private key (0600) and public key (0644). It
// never overwrites a file.
func WriteKeyPair(privPath, pubPath string, k *PrivateKey) error {
	privPEM, err := k.MarshalPEM()
	if err != nil {
		return err
	}
	if err := writeNew(privPath, privPEM, 0o600); err != nil {
		return err
	}
	if err := writeNew(pubPath, k.Public().MarshalPEM(), 0o644); err != nil {
		return errors.Join(err, os.Remove(privPath))
	}
	return nil
}

// writeNew creates path with data and never replaces an existing file. The
// bytes go to path+".tmp" first and are moved into place whole, so a kill
// during the write leaves no half-written key under its real name (decision
// note 0018); a leftover temporary file from an earlier kill is replaced.
func writeNew(path string, data []byte, mode os.FileMode) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("create %s: %w", path, os.ErrExist)
	}
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the leftover %s: %w", tmp, err)
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // path chosen by the user
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", tmp, err), os.Remove(tmp))
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("move %s into place: %w", path, err), os.Remove(tmp))
	}
	return nil
}

// LoadOrCreate loads the private key at privPath, or creates a pair when
// neither file exists. created reports a new key.
func LoadOrCreate(privPath, pubPath string) (k *PrivateKey, created bool, err error) {
	k, err = ReadPrivateKeyFile(privPath)
	if err == nil {
		// A rotation killed between its two writes leaves the private key
		// without its public copy: put it back.
		if _, serr := os.Stat(pubPath); errors.Is(serr, os.ErrNotExist) {
			_ = writeNew(pubPath, k.Public().MarshalPEM(), 0o644)
		}
		return k, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(privPath), 0o700); err != nil {
		return nil, false, fmt.Errorf("create key folder: %w", err)
	}
	if k, err = Generate(); err != nil {
		return nil, false, err
	}
	if err := WriteKeyPair(privPath, pubPath, k); err != nil {
		return nil, false, err
	}
	return k, true, nil
}

// SessionKey holds what one session's files are bound to: a random nonce
// and a naming key. A writer holds the public key, a reader the private key.
type SessionKey struct {
	pub    *PublicKey
	priv   *PrivateKey
	keyID  string
	nonce  [nonceSize]byte
	naming [namingKeySize]byte
}

// KeyID is the recording key this session is encrypted to.
func (s *SessionKey) KeyID() string { return s.keyID }

// NewSessionKey makes a session key for writing and returns the bytes of
// its session.key.enc file:
//
//	magic | key ID length (1) | key ID | nonce (16) | HPKE seal of the naming key
func NewSessionKey(pub *PublicKey) (*SessionKey, []byte, error) {
	s := &SessionKey{pub: pub, keyID: pub.KeyID()}
	if _, err := rand.Read(s.nonce[:]); err != nil {
		return nil, nil, fmt.Errorf("session nonce: %w", err)
	}
	if _, err := rand.Read(s.naming[:]); err != nil {
		return nil, nil, fmt.Errorf("naming key: %w", err)
	}
	sealed, err := hpke.Seal(pub.k, kdf(), aead(), s.info(sessionMagic, ""), s.naming[:])
	if err != nil {
		return nil, nil, fmt.Errorf("seal naming key: %w", err)
	}
	var b bytes.Buffer
	b.WriteString(sessionMagic)
	b.WriteByte(byte(len(s.keyID))) //nolint:gosec // a key ID is 46 characters
	b.WriteString(s.keyID)
	b.Write(s.nonce[:])
	b.Write(sealed)
	return s, b.Bytes(), nil
}

// SessionKeyID returns the recording key ID named in a session.key.enc
// file, without decrypting it.
func SessionKeyID(file []byte) (string, error) {
	rest, ok := bytes.CutPrefix(file, []byte(sessionMagic))
	if !ok || len(rest) < 1 || len(rest) < 1+int(rest[0]) {
		return "", errors.New("not a Pansophical session key file")
	}
	return string(rest[1 : 1+int(rest[0])]), nil
}

// OpenSessionKey decrypts a session.key.enc file for reading, and for
// writing further parts.
func OpenSessionKey(file []byte, priv *PrivateKey) (*SessionKey, error) {
	keyID, err := SessionKeyID(file)
	if err != nil {
		return nil, err
	}
	if keyID != priv.Public().KeyID() {
		return nil, fmt.Errorf("%w (%s)", ErrWrongKey, keyID)
	}
	rest := file[len(sessionMagic)+1+len(keyID):]
	if len(rest) < nonceSize {
		return nil, errors.New("session key file is cut short")
	}
	// The public half lets a sealer append a part to a crashed session
	// (decision note 0010).
	s := &SessionKey{priv: priv, pub: priv.Public(), keyID: keyID}
	copy(s.nonce[:], rest[:nonceSize])
	naming, err := hpke.Open(priv.k, kdf(), aead(), s.info(sessionMagic, ""), rest[nonceSize:])
	if err != nil || len(naming) != namingKeySize {
		return nil, errors.New("session key file does not decrypt: damaged or altered")
	}
	copy(s.naming[:], naming)
	return s, nil
}

// info binds a ciphertext to its purpose, this session and its file.
func (s *SessionKey) info(purpose, name string) []byte {
	b := append([]byte(purpose), s.nonce[:]...)
	return append(b, name...)
}

// BlobName is the file name stem for a blob whose plaintext SHA-256 is
// hexSum: an HMAC under the session's naming key, so file names do not
// reveal content hashes.
func (s *SessionKey) BlobName(hexSum string) string {
	m := hmac.New(sha256.New, s.naming[:])
	m.Write([]byte(hexSum))
	return hex.EncodeToString(m.Sum(nil))
}

// SealBlob encrypts a stored blob (already compressed), bound to this
// session and to its plaintext hash.
func (s *SessionKey) SealBlob(hexSum string, data []byte) ([]byte, error) {
	out, err := hpke.Seal(s.pub.k, kdf(), aead(), s.info(blobInfo, hexSum), data)
	if err != nil {
		return nil, fmt.Errorf("seal blob: %w", err)
	}
	return out, nil
}

// OpenBlob decrypts a blob sealed by SealBlob.
func (s *SessionKey) OpenBlob(hexSum string, data []byte) ([]byte, error) {
	if s.priv == nil {
		return nil, errors.New("session key opened for writing only")
	}
	out, err := hpke.Open(s.priv.k, kdf(), aead(), s.info(blobInfo, hexSum), data)
	if err != nil {
		return nil, errors.New("blob does not decrypt: damaged, altered or from another session")
	}
	return out, nil
}

// File is what a part writer needs from the part file: writes, and
// truncation to undo a partly written frame.
type File interface {
	io.Writer
	Truncate(size int64) error
}

// PartWriter encrypts one part file, one Write per frame. A failed write
// is undone by truncating to the last whole frame, so the file stays
// readable, and the writer is then retired (Broken): writing again would
// reuse the failed frame's nonce with different content, which AES-GCM
// must never do. The caller starts a new part, which has a new key.
type PartWriter struct {
	f      File
	gcm    cipher.AEAD
	frame  uint64
	off    int64
	broken bool
}

// NewPartWriter writes a part header to f, which must be empty, and
// returns a writer for its frames. name is the part's file name.
//
//	header: magic | suite (2) | enc length (2) | enc
//	frame:  length (4) | AES-256-GCM ciphertext, nonce = frame number
func NewPartWriter(f File, s *SessionKey, name string) (*PartWriter, error) {
	if s.pub == nil {
		return nil, errors.New("session key opened for reading only")
	}
	enc, sender, err := hpke.NewSender(s.pub.k, kdf(), aead(), s.info(partMagic, name))
	if err != nil {
		return nil, fmt.Errorf("part key: %w", err)
	}
	key, err := sender.Export(frameKeyCtx, 32)
	if err != nil {
		return nil, fmt.Errorf("part key: %w", err)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	var h bytes.Buffer
	h.WriteString(partMagic)
	_ = binary.Write(&h, binary.BigEndian, Suite)
	_ = binary.Write(&h, binary.BigEndian, uint16(len(enc))) //nolint:gosec // enc is 1,665 bytes
	h.Write(enc)
	if _, err := f.Write(h.Bytes()); err != nil {
		return nil, fmt.Errorf("write part header: %w", err)
	}
	return &PartWriter{f: f, gcm: gcm, off: int64(h.Len())}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return gcm, nil
}

func frameNonce(n uint64) []byte {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[4:], n)
	return nonce
}

// Broken reports that a write failed; the part must not be written to
// again. Its earlier frames stay readable if the undo succeeded.
func (w *PartWriter) Broken() bool { return w.broken }

// Write encrypts p as one frame. It returns len(p) on success.
func (w *PartWriter) Write(p []byte) (int, error) {
	if w.broken {
		return 0, errors.New("part file was retired after a failed write; start a new part")
	}
	if len(p) > MaxFrame {
		return 0, fmt.Errorf("record of %d bytes is larger than a frame", len(p))
	}
	ct := w.gcm.Seal(nil, frameNonce(w.frame), p, nil)
	buf := make([]byte, 4, 4+len(ct))
	binary.BigEndian.PutUint32(buf, uint32(len(ct))) //nolint:gosec // bounded by MaxFrame
	buf = append(buf, ct...)
	n, err := w.f.Write(buf)
	if err != nil || n != len(buf) {
		if err == nil {
			err = io.ErrShortWrite
		}
		w.broken = true
		if terr := w.f.Truncate(w.off); terr != nil {
			err = errors.Join(err, fmt.Errorf("undo partial frame: %w", terr))
		}
		return 0, fmt.Errorf("write frame: %w", err)
	}
	w.off += int64(n)
	w.frame++
	return len(p), nil
}

// FrameError says where decryption of a part stopped.
type FrameError struct {
	Frame  uint64 // frame number, counted from 0
	Offset int64  // byte offset of the frame in the file
	Torn   bool   // the file ends inside this frame (a crash or cut-off)
	Reason string
}

func (e *FrameError) Error() string {
	return fmt.Sprintf("frame %d at byte %d: %s", e.Frame, e.Offset, e.Reason)
}

// DecryptPart decrypts a whole part file. It returns the plaintext of every
// frame before the first problem, and a *FrameError for that problem (or
// another error if the header is unusable). A frame removed, repeated or
// moved fails to decrypt, and so does every frame after it.
func DecryptPart(data []byte, s *SessionKey, name string) ([]byte, error) {
	if s.priv == nil {
		return nil, errors.New("session key opened for writing only")
	}
	rest, ok := bytes.CutPrefix(data, []byte(partMagic))
	if !ok || len(rest) < 4 {
		return nil, errors.New("not an encrypted Pansophical part")
	}
	if suite := binary.BigEndian.Uint16(rest); suite != Suite {
		return nil, fmt.Errorf("unknown suite %d", suite)
	}
	encLen := int(binary.BigEndian.Uint16(rest[2:]))
	rest = rest[4:]
	if len(rest) < encLen {
		return nil, errors.New("part header is cut short")
	}
	recipient, err := hpke.NewRecipient(rest[:encLen], s.priv.k, kdf(), aead(), s.info(partMagic, name))
	if err != nil {
		return nil, errors.New("part header does not decrypt: damaged, renamed, or from another session")
	}
	key, err := recipient.Export(frameKeyCtx, 32)
	if err != nil {
		return nil, fmt.Errorf("part key: %w", err)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	rest = rest[encLen:]
	off := int64(len(data) - len(rest))
	var out []byte
	for frame := uint64(0); len(rest) > 0; frame++ {
		if len(rest) < 4 {
			return out, &FrameError{Frame: frame, Offset: off, Torn: true, Reason: "file ends inside a frame length"}
		}
		n := int(binary.BigEndian.Uint32(rest))
		if n > MaxFrame+gcm.Overhead() {
			return out, &FrameError{Frame: frame, Offset: off, Reason: "frame length is out of range"}
		}
		if len(rest) < 4+n {
			return out, &FrameError{Frame: frame, Offset: off, Torn: true, Reason: "file ends inside a frame"}
		}
		pt, err := gcm.Open(nil, frameNonce(frame), rest[4:4+n], nil)
		if err != nil {
			return out, &FrameError{Frame: frame, Offset: off, Reason: "frame does not decrypt: altered, removed, repeated or moved"}
		}
		out = append(out, pt...)
		rest = rest[4+n:]
		off += int64(4 + n)
	}
	return out, nil
}

// Pick returns the key in keys whose ID is id. When none matches it
// returns the first key given (so opening fails naming the key needed), or
// nil when there is none. Nil entries are skipped.
func Pick(keys []*PrivateKey, id string) *PrivateKey {
	var first *PrivateKey
	for _, k := range keys {
		if k == nil {
			continue
		}
		if first == nil {
			first = k
		}
		if id != "" && k.Public().KeyID() == id {
			return k
		}
	}
	return first
}
