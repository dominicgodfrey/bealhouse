package admin

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/webauthn"
)

// The scope a passkey is registered under is permanent, and the console moves
// from new.thebealhouse.com to thebealhouse.com at the DNS cutover. These tests
// hold the plan for that move: an RP ID of the bare domain, set while the site
// is still on staging, registers passkeys that keep working after SITE_URL
// changes — and without it, the owner's phones are locked out.

func TestTheRPIDDefaultsToTheSitesHost(t *testing.T) {
	rp, err := NewRPWithID("https://new.thebealhouse.com", "", false)
	if err != nil {
		t.Fatalf("building: %v", err)
	}
	if rp.ID != "new.thebealhouse.com" {
		t.Errorf("RP ID %q, want the site's own host", rp.ID)
	}
}

func TestTheRPIDMayBeADomainAboveTheSite(t *testing.T) {
	rp, err := NewRPWithID("https://new.thebealhouse.com", " TheBealHouse.com ", false)
	if err != nil {
		t.Fatalf("building: %v", err)
	}
	if rp.ID != "thebealhouse.com" {
		t.Errorf("RP ID %q, want thebealhouse.com", rp.ID)
	}

	// The scope widens; who may complete a ceremony does not. Before the swap
	// the bare domain is the old site on somebody else's server.
	if len(rp.Origins) != 1 || rp.Origins[0] != "https://new.thebealhouse.com" {
		t.Errorf("origins %q, want only the site's own", rp.Origins)
	}
}

// Each of these is a setting no browser would run a ceremony under, so the
// console refuses to start on it rather than failing on the owner's phone.
func TestAnRPIDTheSiteCannotUseIsRefused(t *testing.T) {
	for _, id := range []string{
		"example.com",            // unrelated
		"ebealhouse.com",         // a suffix of the text, not a parent domain
		"other.thebealhouse.com", // a sibling
		"com",                    // a top-level domain
	} {
		if _, err := NewRPWithID("https://new.thebealhouse.com", id, false); err == nil {
			t.Errorf("RP ID %q was accepted for new.thebealhouse.com", id)
		}
	}
}

func TestAPasskeyEnrolledOnStagingKeepsWorkingOnTheBareDomain(t *testing.T) {
	staging := webAuthnFor(t, "https://new.thebealhouse.com", "thebealhouse.com")
	phone := newVirtualPhone(t)
	user := &account{id: 1, handle: []byte("owner-handle"), name: "The Beal House"}

	cred := phone.register(t, staging, user, "https://new.thebealhouse.com")
	user.creds = []webauthn.Credential{*cred}

	// Still signs in on staging...
	if err := phone.signIn(staging, user, "https://new.thebealhouse.com"); err != nil {
		t.Fatalf("signing in on staging: %v", err)
	}

	// ...and after the swap, where SITE_URL is the bare domain and the RP ID
	// defaults to it.
	live := webAuthnFor(t, "https://thebealhouse.com", "")
	if err := phone.signIn(live, user, "https://thebealhouse.com"); err != nil {
		t.Errorf("the staging passkey does not sign in on the bare domain: %v", err)
	}
}

// What happens without the setting, and why it exists: the passkeys the
// owner's phones hold today are scoped to the staging host.
func TestAPasskeyScopedToTheStagingHostDoesNotSurviveTheSwap(t *testing.T) {
	staging := webAuthnFor(t, "https://new.thebealhouse.com", "")
	phone := newVirtualPhone(t)
	user := &account{id: 1, handle: []byte("owner-handle"), name: "The Beal House"}

	cred := phone.register(t, staging, user, "https://new.thebealhouse.com")
	user.creds = []webauthn.Credential{*cred}

	live := webAuthnFor(t, "https://thebealhouse.com", "")
	if err := phone.signIn(live, user, "https://thebealhouse.com"); err == nil {
		t.Error("a passkey scoped to new.thebealhouse.com signed in on thebealhouse.com")
	}
}

// An assertion minted on another origin under the same RP ID — the old site
// on the bare domain, before the swap — is refused by the staging server.
func TestAnAssertionFromTheBareDomainIsRefusedBeforeTheSwap(t *testing.T) {
	staging := webAuthnFor(t, "https://new.thebealhouse.com", "thebealhouse.com")
	phone := newVirtualPhone(t)
	user := &account{id: 1, handle: []byte("owner-handle"), name: "The Beal House"}

	cred := phone.register(t, staging, user, "https://new.thebealhouse.com")
	user.creds = []webauthn.Credential{*cred}

	if err := phone.signIn(staging, user, "https://thebealhouse.com"); err == nil {
		t.Error("the staging console accepted an assertion made on the bare domain")
	}
}

func webAuthnFor(t *testing.T, siteURL, rpID string) *webauthn.WebAuthn {
	t.Helper()
	rp, err := NewRPWithID(siteURL, rpID, false)
	if err != nil {
		t.Fatalf("building the relying party: %v", err)
	}
	c, err := New(rp, nil, nil)
	if err != nil {
		t.Fatalf("building the console: %v", err)
	}
	return c.wa
}

// virtualPhone is a platform authenticator in software: one P-256 key, "none"
// attestation, user present and verified — what a phone's passkey is, minus
// the secure enclave. It signs whatever RP ID the ceremony names, as a browser
// lets a page do for its own host or any domain above it.
type virtualPhone struct {
	key    *ecdsa.PrivateKey
	credID []byte
	rpID   string
	count  uint32
}

func newVirtualPhone(t *testing.T) *virtualPhone {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &virtualPhone{key: key, credID: id}
}

const (
	flagUserPresent  = 0x01
	flagUserVerified = 0x04
	flagAttested     = 0x40
)

func (p *virtualPhone) authData(rpID string, flags byte, attested []byte) []byte {
	hash := sha256.Sum256([]byte(rpID))
	var out bytes.Buffer
	out.Write(hash[:])
	out.WriteByte(flags)
	_ = binary.Write(&out, binary.BigEndian, p.count)
	out.Write(attested)
	return out.Bytes()
}

func clientData(kind string, challenge protocol.URLEncodedBase64, origin string) []byte {
	raw, _ := json.Marshal(map[string]string{
		"type":      kind,
		"challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin":    origin,
	})
	return raw
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *virtualPhone) register(t *testing.T, wa *webauthn.WebAuthn, user *account, origin string) *webauthn.Credential {
	t.Helper()

	creation, session, err := wa.BeginRegistration(user)
	if err != nil {
		t.Fatalf("beginning registration: %v", err)
	}
	p.rpID = creation.Response.RelyingParty.ID

	cose, err := webauthncbor.Marshal(map[int]any{
		1:  2,  // kty: EC2
		3:  -7, // alg: ES256
		-1: 1,  // crv: P-256
		-2: p.key.X.FillBytes(make([]byte, 32)),
		-3: p.key.Y.FillBytes(make([]byte, 32)),
	})
	if err != nil {
		t.Fatalf("encoding the public key: %v", err)
	}

	var attested bytes.Buffer
	attested.Write(make([]byte, 16)) // AAGUID
	_ = binary.Write(&attested, binary.BigEndian, uint16(len(p.credID)))
	attested.Write(p.credID)
	attested.Write(cose)

	object, err := webauthncbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": p.authData(p.rpID, flagUserPresent|flagUserVerified|flagAttested, attested.Bytes()),
	})
	if err != nil {
		t.Fatalf("encoding the attestation: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"id": b64(p.credID), "rawId": b64(p.credID), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64(clientData("webauthn.create", creation.Response.Challenge, origin)),
			"attestationObject": b64(object),
		},
	})
	parsed, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("parsing the registration: %v", err)
	}
	cred, err := wa.CreateCredential(user, *session, parsed)
	if err != nil {
		t.Fatalf("registering at %s under RP ID %s: %v", origin, p.rpID, err)
	}
	return cred
}

// signIn answers a login challenge from origin, signing for the RP ID the
// passkey was registered under whatever the server asked for.
func (p *virtualPhone) signIn(wa *webauthn.WebAuthn, user *account, origin string) error {
	// A real phone would not even offer a passkey for an RP ID other than the
	// one the server asks for. This one signs anyway, so the server's own
	// check is what is under test.
	assertion, session, err := wa.BeginLogin(user)
	if err != nil {
		return err
	}

	p.count++
	auth := p.authData(p.rpID, flagUserPresent|flagUserVerified, nil)
	cdj := clientData("webauthn.get", assertion.Response.Challenge, origin)
	digest := sha256.Sum256(cdj)
	signed := sha256.Sum256(append(append([]byte{}, auth...), digest[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, p.key, signed[:])
	if err != nil {
		return err
	}

	body, _ := json.Marshal(map[string]any{
		"id": b64(p.credID), "rawId": b64(p.credID), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64(cdj),
			"authenticatorData": b64(auth),
			"signature":         b64(sig),
			"userHandle":        b64(user.handle),
		},
	})
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, err = wa.ValidateLogin(user, *session, parsed)
	return err
}
