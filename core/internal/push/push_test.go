package push

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mustB64(t *testing.T, s string) []byte {
	b, err := b64(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The worked example in RFC 8291, appendix A.
func TestRFC8291Example(t *testing.T) {
	curve := ecdh.P256()
	as, err := curve.NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	ua, err := curve.NewPublicKey(mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := seal(as, ua, mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg"), mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw"), []byte("When I grow up, I want to be a watermelon"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if g := base64.RawURLEncoding.EncodeToString(got); g != want {
		t.Fatalf("body\n got %s\nwant %s", g, want)
	}
}

// decrypt is what the phone does with the body.
func decrypt(t *testing.T, ua *ecdh.PrivateKey, auth, body []byte) []byte {
	salt, idlen := body[:16], int(body[20])
	asPub := body[21 : 21+idlen]
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := ua.ECDH(pub)
	cek, nonce := keys(secret, auth, salt, ua.PublicKey().Bytes(), asPub)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if pt[len(pt)-1] != 2 {
		t.Fatal("missing last-record delimiter")
	}
	return pt[:len(pt)-1]
}

func TestSendRoundTrip(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	var got Notification
	var authz string
	gone := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			gone = true
			w.WriteHeader(http.StatusGone)
			return
		}
		if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" {
			t.Errorf("headers %v", r.Header)
		}
		authz = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(decrypt(t, ua, auth, body), &got)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	m, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.Client = srv.Client()
	enc := base64.RawURLEncoding
	for _, path := range []string{"/ok", "/gone"} {
		var s Subscription
		s.Endpoint = srv.URL + path
		s.Keys.P256dh, s.Keys.Auth = enc.EncodeToString(ua.PublicKey().Bytes()), enc.EncodeToString(auth)
		if err := m.Subscribe(s); err != nil {
			t.Fatal(err)
		}
	}
	n, err := m.Send(context.Background(), Notification{Title: "Answer ready", Body: "Hej", URL: "/#/chat/c1", Tag: "c1"})
	if err != nil || n != 1 {
		t.Fatalf("sent %d, %v", n, err)
	}
	if got.Title != "Answer ready" || got.Body != "Hej" || got.URL != "/#/chat/c1" {
		t.Fatalf("got %+v", got)
	}
	if !gone || m.Count() != 1 {
		t.Fatalf("the gone subscription should be dropped: %d left", m.Count())
	}

	// the VAPID token verifies with the public key the page subscribed with
	parts := strings.SplitN(strings.TrimPrefix(authz, "vapid t="), ", k=", 2)
	if len(parts) != 2 || parts[1] != m.PublicKey() {
		t.Fatalf("authorization %q", authz)
	}
	jwt := strings.Split(parts[0], ".")
	var claims struct {
		Aud string `json:"aud"`
		Sub string `json:"sub"`
	}
	cb, _ := enc.DecodeString(jwt[1])
	json.Unmarshal(cb, &claims)
	if claims.Aud != srv.URL || !strings.HasPrefix(claims.Sub, "https://") {
		t.Fatalf("claims %+v", claims)
	}
	sig, _ := enc.DecodeString(jwt[2])
	pub, _ := enc.DecodeString(m.PublicKey())
	x, y := elliptic.Unmarshal(elliptic.P256(), pub)
	h := sha256.Sum256([]byte(jwt[0] + "." + jwt[1]))
	if !ecdsa.Verify(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("VAPID signature does not verify")
	}

	// the key survives a restart
	m2, _ := Open(strings.TrimSuffix(m.path, "/push.json"))
	if m2.PublicKey() != m.PublicKey() || m2.Count() != 1 {
		t.Fatal("key or subscriptions not kept")
	}
}

func TestSubscribeRejectsHTTP(t *testing.T) {
	m, _ := Open(t.TempDir())
	var s Subscription
	s.Endpoint = "http://example.com/x"
	if m.Subscribe(s) == nil {
		t.Fatal("http push address accepted")
	}
}
