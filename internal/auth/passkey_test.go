package auth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/go-webauthn/webauthn/protocol"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

type fakeAuthenticator struct {
	key       *ecdsa.PrivateKey
	credID    []byte
	rpID      string
	origin    string
	user      string
	userID    string
	userBytes []byte
	signCount uint32
}

func newFakeAuthenticator(t *testing.T, rpID, origin, username, userID string) *fakeAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey() error = %v", err)
	}
	credID := make([]byte, 16)
	if _, err := rand.Read(credID); err != nil {
		t.Fatal(err)
	}
	return &fakeAuthenticator{
		key:       key,
		credID:    credID,
		rpID:      rpID,
		origin:    origin,
		user:      username,
		userID:    userID,
		userBytes: []byte(userID),
	}
}

type passkeyOptions struct {
	RP struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"rp"`
	User struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Challenge        string `json:"challenge"`
	PubKeyCredParams []struct {
		Type string `json:"type"`
		Alg  int    `json:"alg"`
	} `json:"pubKeyCredParams"`
	RelyingPartyID         string `json:"rpId"`
	AllowCredentials       []any  `json:"allowCredentials"`
	ExcludeCredentials     []any  `json:"excludeCredentials"`
	AuthenticatorSelection struct {
		AuthenticatorAttachment string `json:"authenticatorAttachment"`
		RequireResidentKey      *bool  `json:"requireResidentKey"`
		ResidentKey             string `json:"residentKey"`
		UserVerification        string `json:"userVerification"`
	} `json:"authenticatorSelection"`
}

func cborHead(major byte, n int) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	case n < 65536:
		return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
	default:
		return []byte{major<<5 | 26, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	}
}

func cborInt(n int) []byte {
	if n >= 0 {
		return cborHead(0, n)
	}
	return cborHead(1, -1-n)
}

func cborBytes(b []byte) []byte {
	return append(cborHead(2, len(b)), b...)
}

func cborText(s string) []byte {
	return append(cborHead(3, len(s)), []byte(s)...)
}

func cborMapHeader(n int) []byte {
	return cborHead(5, n)
}

func (a *fakeAuthenticator) coseKey() []byte {
	out := cborMapHeader(5)
	out = append(out, cborInt(1)...)
	out = append(out, cborInt(2)...)
	out = append(out, cborInt(3)...)
	out = append(out, cborInt(-7)...)
	out = append(out, cborInt(-1)...)
	out = append(out, cborInt(1)...)
	uncompressed, err := a.key.PublicKey.Bytes()
	if err != nil {
		panic(err)
	}
	out = append(out, cborInt(-2)...)
	out = append(out, cborBytes(uncompressed[1:33])...)
	out = append(out, cborInt(-3)...)
	out = append(out, cborBytes(uncompressed[33:65])...)
	return out
}

func (a *fakeAuthenticator) registrationCredential(t *testing.T, optionsJSON string) string {
	t.Helper()
	var options passkeyOptions
	if err := json.Unmarshal([]byte(optionsJSON), &options); err != nil {
		t.Fatalf("parse creation options: %v", err)
	}
	rpHash := sha256.Sum256([]byte(a.rpID))
	authData := make([]byte, 0, 256)
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x45)
	authData = binary.BigEndian.AppendUint32(authData, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(a.credID)))
	authData = append(authData, a.credID...)
	authData = append(authData, a.coseKey()...)

	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": options.Challenge,
		"origin":    a.origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	attestation := cborMapHeader(3)
	attestation = append(attestation, cborText("fmt")...)
	attestation = append(attestation, cborText("none")...)
	attestation = append(attestation, cborText("attStmt")...)
	attestation = append(attestation, cborMapHeader(0)...)
	attestation = append(attestation, cborText("authData")...)
	attestation = append(attestation, cborBytes(authData)...)

	credentialID := base64.RawURLEncoding.EncodeToString(a.credID)
	response := map[string]any{
		"id":    credentialID,
		"rawId": credentialID,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attestation),
		},
		"clientExtensionResults": map[string]any{},
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func (a *fakeAuthenticator) assertionCredential(t *testing.T, optionsJSON string, userHandle []byte) string {
	t.Helper()
	var options passkeyOptions
	if err := json.Unmarshal([]byte(optionsJSON), &options); err != nil {
		t.Fatalf("parse assertion options: %v", err)
	}
	rpHash := sha256.Sum256([]byte(a.rpID))
	a.signCount++
	authData := make([]byte, 0, 37)
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x05)
	authData = binary.BigEndian.AppendUint32(authData, a.signCount)
	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": options.Challenge,
		"origin":    a.origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte(nil), authData...), clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	credentialID := base64.RawURLEncoding.EncodeToString(a.credID)
	responseBody := map[string]any{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
		"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
		"signature":         base64.RawURLEncoding.EncodeToString(signature),
	}
	if userHandle != nil {
		responseBody["userHandle"] = base64.RawURLEncoding.EncodeToString(userHandle)
	}
	response := map[string]any{
		"id":                     credentialID,
		"rawId":                  credentialID,
		"type":                   "public-key",
		"response":               responseBody,
		"clientExtensionResults": map[string]any{},
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func passkeySpec() *configspec.Spec {
	spec := baseSpec()
	spec.Auth.Builtin.Passkey = configspec.Passkey{
		Enabled: true,
		RPID:    "example.com",
		RPName:  "MotherBase",
		Origins: []string{"https://example.com"},
	}
	return spec
}

func TestPasskeyDisabledAndAuthorization(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	_, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)

	// Act & Assert: disabled passkey
	if _, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "admin"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyLoginBegin(disabled) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{ChallengeId: "x", CredentialJson: "{}"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyLoginFinish(disabled) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyRegisterBeginRequest{})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("PasskeyRegisterBegin(anonymous) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair)); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyRegisterBegin(disabled) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{ChallengeId: "x", CredentialJson: "{}"}, adminPair)); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyRegisterFinish(disabled) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	// Arrange: enabled passkey with non-admin viewer
	env.setSpec(passkeySpec())
	hash, err := auth.HashPassword("viewer-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.st.CreateUser(ctx, "viewer", "viewer@example.com", hash, principal.RoleViewer); err != nil {
		t.Fatal(err)
	}
	viewerLogin, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "viewer",
		Password: "viewer-password",
	}))
	if err != nil {
		t.Fatalf("PasswordLogin(viewer) error = %v", err)
	}
	viewerPair := cookiePair(t, viewerLogin.Header().Get("Set-Cookie"))

	// Act & Assert: viewer forbidden, admin validation
	if _, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, viewerPair)); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("PasskeyRegisterBegin(viewer) code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{ChallengeId: "x", CredentialJson: "{}"}, viewerPair)); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("PasskeyRegisterFinish(viewer) code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{Username: "missing"}, adminPair)); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("PasskeyRegisterBegin(missing user) code = %v, want NotFound", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "missing"})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("PasskeyLoginBegin(missing user) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "viewer"})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("PasskeyLoginBegin(no credentials) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{ChallengeId: "missing", CredentialJson: "{}"})); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("PasskeyLoginFinish(missing challenge) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("PasskeyLoginFinish(empty request) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{}, adminPair)); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("PasskeyRegisterFinish(empty request) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
}

func TestPasskeyRegisterBeginRequestsResidentKey(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	env.setSpec(passkeySpec())
	ctx := context.Background()
	_, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)

	// Act
	begin, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair))
	// Assert
	if err != nil {
		t.Fatalf("PasskeyRegisterBegin() error = %v", err)
	}
	if !strings.Contains(begin.Msg.OptionsJson, `"authenticatorSelection"`) ||
		!strings.Contains(begin.Msg.OptionsJson, `"residentKey":"required"`) {
		t.Errorf("options JSON = %s, want authenticatorSelection.residentKey required", begin.Msg.OptionsJson)
	}
	var options passkeyOptions
	if err := json.Unmarshal([]byte(begin.Msg.OptionsJson), &options); err != nil {
		t.Fatalf("options_json is not valid JSON: %v", err)
	}
	selection := options.AuthenticatorSelection
	if selection.ResidentKey != string(protocol.ResidentKeyRequirementRequired) ||
		selection.RequireResidentKey == nil || !*selection.RequireResidentKey ||
		selection.UserVerification != string(protocol.VerificationPreferred) {
		t.Errorf("authenticatorSelection = %+v, want residentKey required, requireResidentKey true, userVerification preferred", selection)
	}
}

func TestPasskeyFullRegistrationAndLogin(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	env.setSpec(passkeySpec())
	ctx := context.Background()
	admin, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)
	authenticator := newFakeAuthenticator(t, "example.com", "https://example.com", "admin", admin.Id)

	// Act: register begin
	begin, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{
		DisplayName: "Admin User",
	}, adminPair))
	// Assert
	if err != nil {
		t.Fatalf("PasskeyRegisterBegin() error = %v", err)
	}
	if begin.Msg.ChallengeId == "" || begin.Msg.OptionsJson == "" {
		t.Fatal("missing passkey registration options")
	}
	var creationOptions passkeyOptions
	if err := json.Unmarshal([]byte(begin.Msg.OptionsJson), &creationOptions); err != nil {
		t.Fatalf("options_json is not valid JSON: %v", err)
	}
	if creationOptions.RP.ID != "example.com" || creationOptions.RP.Name != "MotherBase" ||
		creationOptions.User.Name != "admin" || creationOptions.User.DisplayName != "Admin User" ||
		creationOptions.Challenge == "" || len(creationOptions.PubKeyCredParams) == 0 {
		t.Errorf("creation options = %+v", creationOptions)
	}

	// Act: register finish
	registration := authenticator.registrationCredential(t, begin.Msg.OptionsJson)
	finish, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    begin.Msg.ChallengeId,
		CredentialJson: registration,
	}, adminPair))
	// Assert
	if err != nil {
		t.Fatalf("PasskeyRegisterFinish() error = %v", err)
	}
	if finish.Msg.User == nil || finish.Msg.User.Id != admin.Id || finish.Msg.User.Username != "admin" {
		t.Errorf("registered user = %+v", finish.Msg.User)
	}
	storedCredentials, err := env.st.PasskeyCredentials(ctx, admin.Id)
	if err != nil || len(storedCredentials) != 1 {
		t.Fatalf("PasskeyCredentials() = %d, %v, want 1", len(storedCredentials), err)
	}
	var storedCredential map[string]any
	if err := json.Unmarshal(storedCredentials[0], &storedCredential); err != nil {
		t.Fatalf("stored credential JSON: %v", err)
	}
	if storedCredential["id"] == nil || storedCredential["publicKey"] == nil {
		t.Errorf("stored credential missing fields: %v", storedCredential)
	}

	// Act: challenge replay rejected
	_, err = rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    begin.Msg.ChallengeId,
		CredentialJson: registration,
	}, adminPair))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("RegisterFinish replay code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: second registration begin excludes existing credential
	begin2, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair))
	if err != nil {
		t.Fatalf("PasskeyRegisterBegin() second error = %v", err)
	}
	var creationOptions2 passkeyOptions
	if err := json.Unmarshal([]byte(begin2.Msg.OptionsJson), &creationOptions2); err != nil {
		t.Fatal(err)
	}
	if len(creationOptions2.ExcludeCredentials) != 1 {
		t.Errorf("excludeCredentials len = %d, want 1", len(creationOptions2.ExcludeCredentials))
	}

	// Act: named login
	loginBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "admin"}))
	if err != nil {
		t.Fatalf("PasskeyLoginBegin() error = %v", err)
	}
	var assertionOptions passkeyOptions
	if err := json.Unmarshal([]byte(loginBegin.Msg.OptionsJson), &assertionOptions); err != nil {
		t.Fatalf("assertion options JSON: %v", err)
	}
	if assertionOptions.Challenge == "" || assertionOptions.RelyingPartyID != "example.com" || len(assertionOptions.AllowCredentials) != 1 {
		t.Errorf("assertion options = %+v", assertionOptions)
	}
	loginFinish, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    loginBegin.Msg.ChallengeId,
		CredentialJson: authenticator.assertionCredential(t, loginBegin.Msg.OptionsJson, authenticator.userBytes),
	}))
	// Assert named login
	if err != nil {
		t.Fatalf("PasskeyLoginFinish() error = %v", err)
	}
	if loginFinish.Msg.User == nil || loginFinish.Msg.User.Username != "admin" {
		t.Errorf("login user = %+v", loginFinish.Msg.User)
	}
	loginCookie := loginFinish.Header().Get("Set-Cookie")
	if loginCookie == "" {
		t.Fatal("PasskeyLoginFinish did not set session cookie")
	}
	who, err := rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, cookiePair(t, loginCookie)))
	if err != nil || !who.Msg.Authenticated || who.Msg.AuthKind != string(principal.KindSession) || who.Msg.User.Username != "admin" {
		t.Errorf("WhoAmI(passkey session) = %+v, %v", who, err)
	}
	updatedRaw, err := env.st.PasskeyByCredentialID(ctx, base64.RawURLEncoding.EncodeToString(authenticator.credID))
	if err != nil {
		t.Fatalf("PasskeyByCredentialID() error = %v", err)
	}
	if updatedRaw.UserID != admin.Id || updatedRaw.CreatedAt.IsZero() {
		t.Errorf("record = %+v", updatedRaw)
	}
	if !strings.Contains(updatedRaw.JSON, `"signCount":1`) {
		t.Errorf("credential signCount not updated: %s", updatedRaw.JSON)
	}

	// Act: replay login finish rejected
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    loginBegin.Msg.ChallengeId,
		CredentialJson: authenticator.assertionCredential(t, loginBegin.Msg.OptionsJson, authenticator.userBytes),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("LoginFinish replay code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: discoverable login
	discoverBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{}))
	if err != nil {
		t.Fatalf("PasskeyLoginBegin(discoverable) error = %v", err)
	}
	var discoverOptions passkeyOptions
	if err := json.Unmarshal([]byte(discoverBegin.Msg.OptionsJson), &discoverOptions); err != nil {
		t.Fatal(err)
	}
	if len(discoverOptions.AllowCredentials) != 0 {
		t.Errorf("discoverable allowCredentials len = %d, want 0", len(discoverOptions.AllowCredentials))
	}
	discoverFinish, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    discoverBegin.Msg.ChallengeId,
		CredentialJson: authenticator.assertionCredential(t, discoverBegin.Msg.OptionsJson, []byte(admin.Id)),
	}))
	if err != nil {
		t.Fatalf("PasskeyLoginFinish(discoverable) error = %v", err)
	}
	if discoverFinish.Msg.User == nil || discoverFinish.Msg.User.Id != admin.Id {
		t.Errorf("discoverable login user = %+v", discoverFinish.Msg.User)
	}
	if discoverFinish.Header().Get("Set-Cookie") == "" {
		t.Error("discoverable login did not set cookie")
	}
	updatedRaw, err = env.st.PasskeyByCredentialID(ctx, base64.RawURLEncoding.EncodeToString(authenticator.credID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(updatedRaw.JSON, `"signCount":3`) {
		t.Errorf("credential signCount not updated on discoverable login: %s", updatedRaw.JSON)
	}

	// Act: wrong signature rejected
	wrongBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "admin"}))
	if err != nil {
		t.Fatal(err)
	}
	wrongAuth := newFakeAuthenticator(t, "example.com", "https://example.com", "admin", admin.Id)
	wrongAuth.credID = authenticator.credID
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    wrongBegin.Msg.ChallengeId,
		CredentialJson: wrongAuth.assertionCredential(t, wrongBegin.Msg.OptionsJson, []byte(admin.Id)),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("wrong signature code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: discoverable userHandle mismatch rejected
	mismatchBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    mismatchBegin.Msg.ChallengeId,
		CredentialJson: authenticator.assertionCredential(t, mismatchBegin.Msg.OptionsJson, []byte("wrong-user-handle")),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("userHandle mismatch code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: unknown credential discoverable rejected
	unknownBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	unknownAuth := newFakeAuthenticator(t, "example.com", "https://example.com", "admin", admin.Id)
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    unknownBegin.Msg.ChallengeId,
		CredentialJson: unknownAuth.assertionCredential(t, unknownBegin.Msg.OptionsJson, []byte(admin.Id)),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("unknown credential code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: malformed credential JSON and unknown challenge
	malformedBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "admin"}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    malformedBegin.Msg.ChallengeId,
		CredentialJson: "not-json",
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("malformed credential code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    "unknown-challenge",
		CredentialJson: "{}",
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("unknown challenge code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: expired challenge rejected
	expiredBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{Username: "admin"}))
	if err != nil {
		t.Fatal(err)
	}
	env.advance(6 * time.Minute)
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    expiredBegin.Msg.ChallengeId,
		CredentialJson: authenticator.assertionCredential(t, expiredBegin.Msg.OptionsJson, []byte(admin.Id)),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("expired challenge code = %v, want Unauthenticated", connect.CodeOf(err))
	}
}

func TestPasskeyRegisterFinishBindsActor(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	env.setSpec(passkeySpec())
	ctx := context.Background()
	admin, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)
	tokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "other-admin", Role: motherbasev1.Role_ROLE_ADMIN,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}
	authenticator := newFakeAuthenticator(t, "example.com", "https://example.com", "admin", admin.Id)
	begin, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair))
	if err != nil {
		t.Fatalf("PasskeyRegisterBegin() error = %v", err)
	}
	request := connect.NewRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    begin.Msg.ChallengeId,
		CredentialJson: authenticator.registrationCredential(t, begin.Msg.OptionsJson),
	})
	request.Header().Set("Authorization", "Bearer "+tokenResp.Msg.Secret)

	// Act: a different actor cannot finish the ceremony
	_, err = rawClient.PasskeyRegisterFinish(ctx, request)

	// Assert
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("PasskeyRegisterFinish(other actor) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	credentials, err := env.st.PasskeyCredentials(ctx, admin.Id)
	if err != nil || len(credentials) != 0 {
		t.Fatalf("credentials after rejected finish = %d, %v", len(credentials), err)
	}
	challengeReplay, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    begin.Msg.ChallengeId,
		CredentialJson: authenticator.registrationCredential(t, begin.Msg.OptionsJson),
	}, adminPair))
	if connect.CodeOf(err) != connect.CodeUnauthenticated || challengeReplay != nil {
		t.Fatalf("challenge replay code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	// Original actor can still finish a fresh ceremony
	begin2, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    begin2.Msg.ChallengeId,
		CredentialJson: authenticator.registrationCredential(t, begin2.Msg.OptionsJson),
	}, adminPair)); err != nil {
		t.Fatalf("PasskeyRegisterFinish(original actor) error = %v", err)
	}
}

func TestPasskeySessionCacheBounded(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	env.setSpec(passkeySpec())
	ctx := context.Background()
	admin, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)
	authenticator := newFakeAuthenticator(t, "example.com", "https://example.com", "admin", admin.Id)
	registerBegin, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair))
	if err != nil {
		t.Fatalf("PasskeyRegisterBegin() error = %v", err)
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId:    registerBegin.Msg.ChallengeId,
		CredentialJson: authenticator.registrationCredential(t, registerBegin.Msg.OptionsJson),
	}, adminPair)); err != nil {
		t.Fatalf("PasskeyRegisterFinish() error = %v", err)
	}

	// Act: fill passkey session cache beyond bound
	firstBegin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{}))
	if err != nil {
		t.Fatalf("PasskeyLoginBegin(first) error = %v", err)
	}
	firstID := firstBegin.Msg.ChallengeId
	firstOptions := firstBegin.Msg.OptionsJson
	var lastID, lastOptions string
	for i := 0; i < 1024; i++ {
		begin, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{}))
		if err != nil {
			t.Fatalf("PasskeyLoginBegin(%d) error = %v", i, err)
		}
		lastID = begin.Msg.ChallengeId
		lastOptions = begin.Msg.OptionsJson
	}

	// Assert: oldest session was evicted, newest remains usable
	_, err = rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    firstID,
		CredentialJson: authenticator.assertionCredential(t, firstOptions, []byte(admin.Id)),
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("PasskeyLoginFinish(evicted) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	loginFinish, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId:    lastID,
		CredentialJson: authenticator.assertionCredential(t, lastOptions, []byte(admin.Id)),
	}))
	if err != nil {
		t.Fatalf("PasskeyLoginFinish(newest) error = %v", err)
	}
	if loginFinish.Header().Get("Set-Cookie") == "" {
		t.Error("PasskeyLoginFinish(newest) did not set session cookie")
	}

	// Assert: expired sessions are purged
	env.advance(6 * time.Minute)
	if _, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{})); err != nil {
		t.Fatalf("PasskeyLoginBegin(after expiry) error = %v", err)
	}
}
