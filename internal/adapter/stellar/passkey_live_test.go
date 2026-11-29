package stellar

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"os"
	"testing"
	"time"
)

// fakeAuthenticator signs like a WebAuthn platform authenticator.
type fakeAuthenticator struct{ key *ecdsa.PrivateKey }

func (f fakeAuthenticator) assert(challengeB64 string) (authData, clientData, der []byte) {
	authData = make([]byte, 37)
	rpHash := sha256.Sum256([]byte("callit.my"))
	copy(authData, rpHash[:])
	authData[32] = 0x05 // user present + verified
	clientData = []byte(fmt.Sprintf(`{"type":"webauthn.get","challenge":"%s","origin":"https://callit.my","crossOrigin":false}`, challengeB64))
	ch := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), ch[:]...))
	der, _ = ecdsa.SignASN1(rand.Reader, f.key, digest[:])
	return
}

func TestPasskeyWalletLive(t *testing.T) {
	admin, sponsor := os.Getenv("STELLAR_ADMIN_SECRET"), os.Getenv("STELLAR_SPONSOR_SECRET")
	if admin == "" || sponsor == "" {
		t.Skip("set STELLAR_ADMIN_SECRET and STELLAR_SPONSOR_SECRET to run")
	}
	a, err := NewArena(DefaultTestnetConfig(), admin, sponsor, "lagos_showcase")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pub, err := PasskeyPublicKey(spki)
	if err != nil {
		t.Fatal(err)
	}
	auth := fakeAuthenticator{key}

	wallet, deployTx, fundTx, err := a.DeployPasskeyWallet(ctx, pub, 10)
	if err != nil {
		t.Fatal("deploy:", err)
	}
	t.Logf("wallet %s deploy %s fund %s", wallet, deployTx, fundTx)
	if bal, _ := a.USDCBalance(ctx, wallet); bal != 10 {
		t.Fatalf("balance %v, want 10", bal)
	}

	id := fmt.Sprintf("pk%d", time.Now().Unix())
	if _, err := a.CreateMarket(ctx, id, "Passkey test market?", uint64(time.Now().Add(24*time.Hour).Unix()), 200); err != nil {
		t.Fatal("create:", err)
	}

	// A signature over a different challenge must fail.
	c, err := a.PreparePasskeyBet(ctx, wallet, id, true, 2)
	if err != nil {
		t.Fatal("prepare:", err)
	}
	ad, cd, sig := auth.assert("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	if _, err := a.SubmitPasskey(ctx, c.ID, wallet, ad, cd, sig); err == nil {
		t.Fatal("wrong challenge was accepted")
	}

	c, err = a.PreparePasskeyBet(ctx, wallet, id, true, 2)
	if err != nil {
		t.Fatal("prepare:", err)
	}
	ad, cd, sig = auth.assert(c.ChallengeB64())
	hash, err := a.SubmitPasskey(ctx, c.ID, wallet, ad, cd, sig)
	if err != nil {
		t.Fatal("bet:", err)
	}
	t.Logf("passkey bet %s", hash)
	pos, err := a.GetPosition(ctx, id, wallet)
	if err != nil || pos.YesUSDC != 2 {
		t.Fatalf("position %+v %v", pos, err)
	}

	if _, err := a.Resolve(ctx, id, true, sha256.Sum256([]byte("evidence")), "https://callit.my"); err != nil {
		t.Fatal("resolve:", err)
	}
	c, err = a.PreparePasskeyClaim(ctx, wallet, id)
	if err != nil {
		t.Fatal("prepare claim:", err)
	}
	ad, cd, sig = auth.assert(c.ChallengeB64())
	hash, err = a.SubmitPasskey(ctx, c.ID, wallet, ad, cd, sig)
	if err != nil {
		t.Fatal("claim:", err)
	}
	bal, _ := a.USDCBalance(ctx, wallet)
	t.Logf("passkey claim %s balance %v", hash, bal)
	if bal < 9.9 {
		t.Fatalf("balance after claim %v", bal)
	}
}
