// Package push sends phone notifications ("your answer is ready") with Web
// Push: the phone's browser gives an address at Apple's or Google's push
// service, and uniq-core posts an encrypted message there (RFC 8291), signed
// with its own key (VAPID, RFC 8292). No account or third-party service needed.
package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Subject identifies the sender to the push services (they require a URL or mailto).
const Subject = "https://github.com/petrusbering3-ship-it/uniq"

type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

type Notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url,omitempty"` // opened when tapped, e.g. "/#/chat/c123"
	Tag   string `json:"tag,omitempty"` // a newer one with the same tag replaces the older
}

type saved struct {
	Key  string         `json:"vapidKey"` // private key, base64url
	Subs []Subscription `json:"subs"`
}

type Manager struct {
	path   string
	Client *http.Client
	Now    func() time.Time

	mu  sync.Mutex
	key *ecdsa.PrivateKey
	s   saved
}

// Open loads push.json from dir, making the signing key the first time.
func Open(dir string) (*Manager, error) {
	m := &Manager{path: filepath.Join(dir, "push.json"), Client: &http.Client{Timeout: 20 * time.Second}, Now: time.Now}
	if b, err := os.ReadFile(m.path); err == nil {
		json.Unmarshal(b, &m.s)
	}
	if m.s.Key != "" {
		d, err := base64.RawURLEncoding.DecodeString(m.s.Key)
		if err == nil {
			m.key, err = ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
		}
		if err != nil {
			m.key = nil
		}
	}
	if m.key == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		raw, err := k.Bytes()
		if err != nil {
			return nil, err
		}
		m.key, m.s.Key = k, base64.RawURLEncoding.EncodeToString(raw)
		if err := m.save(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *Manager) save() error {
	b, _ := json.MarshalIndent(m.s, "", "  ")
	os.MkdirAll(filepath.Dir(m.path), 0o755)
	return os.WriteFile(m.path, b, 0o600)
}

// PublicKey is what the page passes to pushManager.subscribe (base64url).
func (m *Manager) PublicKey() string {
	pub, _ := m.key.PublicKey.Bytes()
	return base64.RawURLEncoding.EncodeToString(pub)
}

// Count is how many phones (browsers) get notifications.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.s.Subs)
}

// Subscribe adds a phone. Only https push services are accepted.
func (m *Manager) Subscribe(s Subscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("push address must be https")
	}
	if p, err := b64(s.Keys.P256dh); err != nil || len(p) != 65 {
		return errors.New("bad p256dh key")
	}
	if a, err := b64(s.Keys.Auth); err != nil || len(a) < 16 {
		return errors.New("bad auth secret")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, x := range m.s.Subs {
		if x.Endpoint == s.Endpoint {
			m.s.Subs[i] = s
			return m.save()
		}
	}
	m.s.Subs = append(m.s.Subs, s)
	if len(m.s.Subs) > 20 {
		m.s.Subs = m.s.Subs[len(m.s.Subs)-20:]
	}
	return m.save()
}

func (m *Manager) Unsubscribe(endpoint string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.s.Subs[:0]
	for _, x := range m.s.Subs {
		if x.Endpoint != endpoint {
			out = append(out, x)
		}
	}
	m.s.Subs = out
	return m.save()
}

// Send delivers n to every subscribed phone. Phones whose subscription is gone
// (404/410 from the push service) are dropped. Returns how many got it.
func (m *Manager) Send(ctx context.Context, n Notification) (int, error) {
	m.mu.Lock()
	subs := append([]Subscription(nil), m.s.Subs...)
	m.mu.Unlock()
	payload, _ := json.Marshal(n)
	sent := 0
	var errs []string
	for _, s := range subs {
		code, err := m.send(ctx, s, payload, n.Tag)
		switch {
		case err != nil:
			errs = append(errs, err.Error())
		case code == http.StatusNotFound || code == http.StatusGone:
			m.Unsubscribe(s.Endpoint)
		case code >= 200 && code < 300:
			sent++
		default:
			errs = append(errs, fmt.Sprintf("push service answered %d", code))
		}
	}
	if len(errs) > 0 {
		return sent, errors.New(strings.Join(errs, "; "))
	}
	return sent, nil
}

func (m *Manager) send(ctx context.Context, s Subscription, payload []byte, tag string) (int, error) {
	body, err := encrypt(s, payload)
	if err != nil {
		return 0, err
	}
	u, _ := url.Parse(s.Endpoint)
	jwt, err := m.vapid(u.Scheme + "://" + u.Host)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "normal")
	if tag != "" {
		req.Header.Set("Topic", topic(tag))
	}
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+m.PublicKey())
	r, err := m.Client.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	r.Body.Close()
	return r.StatusCode, nil
}

// topic: the Topic header allows only 32 URL-safe base64 characters.
func topic(tag string) string {
	h := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(h[:])[:32]
}

// vapid signs a JWT for the push service at aud (ES256, raw r||s).
func (m *Manager) vapid(aud string) (string, error) {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": aud, "exp": m.Now().Add(12 * time.Hour).Unix(), "sub": Subject})
	unsigned := head + "." + enc.EncodeToString(claims)
	h := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, m.key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + enc.EncodeToString(sig), nil
}

// encrypt is RFC 8291 with the aes128gcm content coding (RFC 8188), one record.
func encrypt(s Subscription, plaintext []byte) ([]byte, error) {
	uaPub, err := b64(s.Keys.P256dh)
	if err != nil {
		return nil, err
	}
	auth, err := b64(s.Keys.Auth)
	if err != nil {
		return nil, err
	}
	curve := ecdh.P256()
	ua, err := curve.NewPublicKey(uaPub)
	if err != nil {
		return nil, fmt.Errorf("phone key: %w", err)
	}
	as, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return seal(as, ua, auth, salt, plaintext)
}

func seal(as *ecdh.PrivateKey, ua *ecdh.PublicKey, auth, salt, plaintext []byte) ([]byte, error) {
	secret, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	cek, nonce := keys(secret, auth, salt, ua.Bytes(), asPub)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	ct := gcm.Seal(nil, nonce, append(append([]byte{}, plaintext...), 0x02), nil) // 0x02: last record
	var out bytes.Buffer
	out.Write(salt)
	binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	out.Write(ct)
	return out.Bytes(), nil
}

func keys(secret, auth, salt, uaPub, asPub []byte) (cek, nonce []byte) {
	info := append(append([]byte("WebPush: info\x00"), uaPub...), asPub...)
	ikm := hkdf(auth, secret, info, 32)
	cek = hkdf(salt, ikm, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce = hkdf(salt, ikm, []byte("Content-Encoding: nonce\x00"), 12)
	return
}

// hkdf for outputs up to 32 bytes (one HMAC block).
func hkdf(salt, ikm, info []byte, n int) []byte {
	ext := hmac.New(sha256.New, salt)
	ext.Write(ikm)
	prk := ext.Sum(nil)
	exp := hmac.New(sha256.New, prk)
	exp.Write(info)
	exp.Write([]byte{1})
	return exp.Sum(nil)[:n]
}

// b64 accepts the base64url the browser gives, with or without padding.
func b64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}
