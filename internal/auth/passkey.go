package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

const passkeySessionTTL = 5 * time.Minute

type passkeyCeremony int

const (
	passkeyCeremonyRegister passkeyCeremony = iota + 1
	passkeyCeremonyLogin
)

type passkeySession struct {
	session      webauthn.SessionData
	userID       string
	actorID      string
	displayName  string
	kind         passkeyCeremony
	discoverable bool
	expiresAt    time.Time
	storedSeq    uint64
}

type webAuthnUser struct {
	user        store.User
	displayName string
	credentials []webauthn.Credential
}

func (u *webAuthnUser) WebAuthnID() []byte {
	return []byte(u.user.ID)
}

func (u *webAuthnUser) WebAuthnName() string {
	return u.user.Username
}

func (u *webAuthnUser) WebAuthnDisplayName() string {
	if u.displayName != "" {
		return u.displayName
	}
	if u.user.Email != "" {
		return u.user.Email
	}
	return u.user.Username
}

func (u *webAuthnUser) WebAuthnCredentials() []webauthn.Credential {
	return u.credentials
}

func (s *Service) newWebAuthn() (*webauthn.WebAuthn, error) {
	spec := s.currentSpec()
	if authMode(spec) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("passkey authentication is disabled in perimeter mode"))
	}
	cfg := spec.Auth.Builtin.Passkey
	if !cfg.Enabled {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("passkey authentication is disabled"))
	}
	origins := append([]string(nil), cfg.Origins...)
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.RPID,
		RPDisplayName: cfg.RPName,
		RPOrigins:     origins,
	})
	if err != nil {
		s.opts.Logger.Debug("passkey configuration invalid", "error", err)
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("passkey authentication is not configured"))
	}
	return wa, nil
}

func (s *Service) purgePasskeySessionsLocked(now time.Time) {
	for id := range s.passkeySessions {
		if !s.passkeySessions[id].expiresAt.After(now) {
			delete(s.passkeySessions, id)
		}
	}
}

func (s *Service) storePasskeySession(session *passkeySession) (string, error) {
	challengeID, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	s.passkeyMu.Lock()
	defer s.passkeyMu.Unlock()
	s.purgePasskeySessionsLocked(now)
	if len(s.passkeySessions) >= maxPendingAuthFlows {
		var (
			oldestID     string
			oldestExpiry time.Time
			oldestSeq    uint64
		)
		for id := range s.passkeySessions {
			existing := s.passkeySessions[id]
			if oldestID == "" || existing.expiresAt.Before(oldestExpiry) ||
				(existing.expiresAt.Equal(oldestExpiry) && existing.storedSeq < oldestSeq) {
				oldestID = id
				oldestExpiry = existing.expiresAt
				oldestSeq = existing.storedSeq
			}
		}
		if oldestID != "" {
			delete(s.passkeySessions, oldestID)
		}
	}
	s.passkeySeq++
	session.storedSeq = s.passkeySeq
	s.passkeySessions[challengeID] = *session
	return challengeID, nil
}

func principalActorID(p *principal.Principal) string {
	if p == nil {
		return ""
	}
	switch p.Kind {
	case principal.KindSession:
		if p.UserID != "" {
			return "user:" + p.UserID
		}
	case principal.KindAPIToken:
		if p.TokenID != "" {
			return "token:" + p.TokenID
		}
	case principal.KindPerimeter:
		if p.Username != "" {
			return "perimeter:" + p.Username
		}
	}
	if p.UserID != "" {
		return "user:" + p.UserID
	}
	if p.TokenID != "" {
		return "token:" + p.TokenID
	}
	if p.Username != "" {
		return string(p.Kind) + ":" + p.Username
	}
	return ""
}

func (s *Service) consumePasskeySession(challengeID string) (passkeySession, bool) {
	if challengeID == "" {
		return passkeySession{}, false
	}
	now := s.now()
	s.passkeyMu.Lock()
	defer s.passkeyMu.Unlock()
	s.purgePasskeySessionsLocked(now)
	session, ok := s.passkeySessions[challengeID]
	if !ok {
		return passkeySession{}, false
	}
	delete(s.passkeySessions, challengeID)
	if !session.expiresAt.After(now) {
		return passkeySession{}, false
	}
	return session, true
}

func (s *Service) loadUserCredentials(ctx context.Context, userID string) ([]webauthn.Credential, error) {
	rawRecords, err := s.opts.Store.PasskeyCredentials(ctx, userID)
	if err != nil {
		return nil, err
	}
	credentials := make([]webauthn.Credential, 0, len(rawRecords))
	for _, raw := range rawRecords {
		var credential webauthn.Credential
		if err := json.Unmarshal(raw, &credential); err != nil {
			s.opts.Logger.Debug("skip malformed stored passkey credential", "error", err)
			continue
		}
		credentials = append(credentials, credential)
	}
	return credentials, nil
}

func credentialIDString(id []byte) string {
	return base64.RawURLEncoding.EncodeToString(id)
}

func passkeyFailed() error {
	return connect.NewError(connect.CodeUnauthenticated, errors.New("passkey authentication failed"))
}

func (s *Service) resolvePasskeyActor(ctx context.Context, p *principal.Principal, username string) (store.User, error) {
	if strings.TrimSpace(username) != "" {
		name := normalizeUsername(strings.TrimSpace(username))
		if !validUsername(name) {
			return store.User{}, connect.NewError(connect.CodeNotFound, errors.New("user not found"))
		}
		user, err := s.opts.Store.UserByUsername(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return store.User{}, connect.NewError(connect.CodeNotFound, errors.New("user not found"))
		}
		if err != nil {
			return store.User{}, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
		}
		return user, nil
	}
	if p.UserID != "" {
		user, err := s.opts.Store.UserByID(ctx, p.UserID)
		if err == nil {
			return user, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return store.User{}, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
		}
	}
	if p.Username != "" {
		user, err := s.opts.Store.UserByUsername(ctx, normalizeUsername(p.Username))
		if err == nil {
			return user, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return store.User{}, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
		}
	}
	return store.User{}, connect.NewError(connect.CodeUnauthenticated, errors.New("user not found for passkey"))
}

func (s *Service) PasskeyRegisterBegin(ctx context.Context, req *connect.Request[motherbasev1.PasskeyRegisterBeginRequest]) (*connect.Response[motherbasev1.PasskeyRegisterBeginResponse], error) {
	if authMode(s.currentSpec()) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("passkey authentication is disabled in perimeter mode"))
	}
	p, err := requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	wa, err := s.newWebAuthn()
	if err != nil {
		return nil, err
	}
	user, err := s.resolvePasskeyActor(ctx, &p, req.Msg.Username)
	if err != nil {
		return nil, err
	}
	credentials, err := s.loadUserCredentials(ctx, user.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load passkeys"))
	}
	displayName := strings.TrimSpace(req.Msg.DisplayName)
	if displayName == "" {
		displayName = user.Username
	}
	exclusions := make([]protocol.CredentialDescriptor, 0, len(credentials))
	for i := range credentials {
		exclusions = append(exclusions, credentials[i].Descriptor())
	}
	wuser := &webAuthnUser{user: user, displayName: displayName, credentials: credentials}
	creation, sessionData, err := wa.BeginRegistration(
		wuser,
		webauthn.WithExclusions(exclusions),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			RequireResidentKey: protocol.ResidentKeyRequired(),
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationPreferred,
		}),
	)
	if err != nil {
		s.opts.Logger.Debug("passkey registration begin failed", "error", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to begin passkey registration"))
	}
	optionsJSON, err := json.Marshal(creation.Response)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to encode passkey options"))
	}
	sessionData.Expires = time.Time{}
	challengeID, err := s.storePasskeySession(&passkeySession{
		session:     *sessionData,
		userID:      user.ID,
		actorID:     principalActorID(&p),
		displayName: displayName,
		kind:        passkeyCeremonyRegister,
		expiresAt:   s.now().Add(passkeySessionTTL),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to store passkey challenge"))
	}
	return connect.NewResponse(&motherbasev1.PasskeyRegisterBeginResponse{
		ChallengeId: challengeID,
		OptionsJson: string(optionsJSON),
	}), nil
}

func (s *Service) PasskeyRegisterFinish(ctx context.Context, req *connect.Request[motherbasev1.PasskeyRegisterFinishRequest]) (*connect.Response[motherbasev1.PasskeyRegisterFinishResponse], error) {
	if authMode(s.currentSpec()) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("passkey authentication is disabled in perimeter mode"))
	}
	p, err := requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil || strings.TrimSpace(req.Msg.ChallengeId) == "" || strings.TrimSpace(req.Msg.CredentialJson) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("challenge_id and credential_json are required"))
	}
	wa, err := s.newWebAuthn()
	if err != nil {
		return nil, err
	}
	session, ok := s.consumePasskeySession(req.Msg.ChallengeId)
	if !ok || session.kind != passkeyCeremonyRegister {
		return nil, passkeyFailed()
	}
	actorID := principalActorID(&p)
	if actorID == "" || session.actorID != actorID {
		return nil, passkeyFailed()
	}
	user, err := s.opts.Store.UserByID(ctx, session.userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, passkeyFailed()
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
	}
	credentials, err := s.loadUserCredentials(ctx, user.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load passkeys"))
	}
	wuser := &webAuthnUser{user: user, displayName: session.displayName, credentials: credentials}
	parsed, err := protocol.ParseCredentialCreationResponseBytes([]byte(req.Msg.CredentialJson))
	if err != nil {
		s.opts.Logger.Debug("passkey registration parse failed", "error", err)
		return nil, passkeyFailed()
	}
	credential, err := wa.CreateCredential(wuser, session.session, parsed)
	if err != nil {
		s.opts.Logger.Debug("passkey registration verification failed", "error", err)
		return nil, passkeyFailed()
	}
	encoded, err := json.Marshal(credential)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to encode passkey credential"))
	}
	if err := s.opts.Store.SavePasskeyCredential(ctx, user.ID, credentialIDString(credential.ID), string(encoded), s.now()); err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to store passkey credential"))
	}
	return connect.NewResponse(&motherbasev1.PasskeyRegisterFinishResponse{User: protoUser(&user)}), nil
}

func (s *Service) PasskeyLoginBegin(ctx context.Context, req *connect.Request[motherbasev1.PasskeyLoginBeginRequest]) (*connect.Response[motherbasev1.PasskeyLoginBeginResponse], error) {
	wa, err := s.newWebAuthn()
	if err != nil {
		return nil, err
	}
	username := ""
	if req != nil && req.Msg != nil {
		username = strings.TrimSpace(req.Msg.Username)
	}
	var (
		assertion    *protocol.CredentialAssertion
		sessionData  *webauthn.SessionData
		userID       string
		discoverable bool
	)
	if username == "" {
		assertion, sessionData, err = wa.BeginDiscoverableLogin()
		discoverable = true
		if err != nil {
			s.opts.Logger.Debug("passkey discoverable login begin failed", "error", err)
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to begin passkey login"))
		}
	} else {
		name := normalizeUsername(username)
		if !validUsername(name) {
			return nil, passkeyFailed()
		}
		user, lookupErr := s.opts.Store.UserByUsername(ctx, name)
		if errors.Is(lookupErr, store.ErrNotFound) {
			return nil, passkeyFailed()
		}
		if lookupErr != nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
		}
		credentials, credErr := s.loadUserCredentials(ctx, user.ID)
		if credErr != nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load passkeys"))
		}
		if len(credentials) == 0 {
			return nil, passkeyFailed()
		}
		wuser := &webAuthnUser{user: user, displayName: user.Username, credentials: credentials}
		assertion, sessionData, err = wa.BeginLogin(wuser)
		if err != nil {
			s.opts.Logger.Debug("passkey login begin failed", "error", err)
			return nil, passkeyFailed()
		}
		userID = user.ID
	}
	optionsJSON, err := json.Marshal(assertion.Response)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to encode passkey options"))
	}
	sessionData.Expires = time.Time{}
	challengeID, err := s.storePasskeySession(&passkeySession{
		session:      *sessionData,
		userID:       userID,
		kind:         passkeyCeremonyLogin,
		discoverable: discoverable,
		expiresAt:    s.now().Add(passkeySessionTTL),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to store passkey challenge"))
	}
	return connect.NewResponse(&motherbasev1.PasskeyLoginBeginResponse{
		ChallengeId: challengeID,
		OptionsJson: string(optionsJSON),
	}), nil
}

func (s *Service) PasskeyLoginFinish(ctx context.Context, req *connect.Request[motherbasev1.PasskeyLoginFinishRequest]) (*connect.Response[motherbasev1.PasskeyLoginFinishResponse], error) {
	if req == nil || req.Msg == nil || strings.TrimSpace(req.Msg.ChallengeId) == "" || strings.TrimSpace(req.Msg.CredentialJson) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("challenge_id and credential_json are required"))
	}
	wa, err := s.newWebAuthn()
	if err != nil {
		return nil, err
	}
	session, ok := s.consumePasskeySession(req.Msg.ChallengeId)
	if !ok || session.kind != passkeyCeremonyLogin {
		return nil, passkeyFailed()
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(req.Msg.CredentialJson))
	if err != nil {
		s.opts.Logger.Debug("passkey login parse failed", "error", err)
		return nil, passkeyFailed()
	}
	var (
		user       store.User
		credential *webauthn.Credential
	)
	if session.discoverable {
		handler := func(rawID, userHandle []byte) (webauthn.User, error) {
			record, lookupErr := s.opts.Store.PasskeyByCredentialID(ctx, credentialIDString(rawID))
			if lookupErr != nil {
				return nil, errors.New("unknown credential")
			}
			found, lookupErr := s.opts.Store.UserByID(ctx, record.UserID)
			if lookupErr != nil {
				return nil, errors.New("unknown user")
			}
			credentials, credErr := s.loadUserCredentials(ctx, found.ID)
			if credErr != nil {
				return nil, credErr
			}
			return &webAuthnUser{user: found, displayName: found.Username, credentials: credentials}, nil
		}
		result, verified, verifyErr := wa.ValidatePasskeyLogin(handler, session.session, parsed)
		if verifyErr != nil {
			s.opts.Logger.Debug("passkey discoverable login verification failed", "error", verifyErr)
			return nil, passkeyFailed()
		}
		wuser, ok := result.(*webAuthnUser)
		if !ok {
			return nil, passkeyFailed()
		}
		user = wuser.user
		credential = verified
	} else {
		found, lookupErr := s.opts.Store.UserByID(ctx, session.userID)
		if errors.Is(lookupErr, store.ErrNotFound) {
			return nil, passkeyFailed()
		}
		if lookupErr != nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load user"))
		}
		credentials, credErr := s.loadUserCredentials(ctx, found.ID)
		if credErr != nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to load passkeys"))
		}
		wuser := &webAuthnUser{user: found, displayName: found.Username, credentials: credentials}
		verified, verifyErr := wa.ValidateLogin(wuser, session.session, parsed)
		if verifyErr != nil {
			s.opts.Logger.Debug("passkey login verification failed", "error", verifyErr)
			return nil, passkeyFailed()
		}
		user = found
		credential = verified
	}
	encoded, err := json.Marshal(credential)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to encode passkey credential"))
	}
	if err := s.opts.Store.UpdatePasskeyCredential(ctx, credentialIDString(credential.ID), string(encoded), s.now()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, passkeyFailed()
		}
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to update passkey credential"))
	}
	cookie, err := s.createSession(ctx, user.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create session"))
	}
	response := connect.NewResponse(&motherbasev1.PasskeyLoginFinishResponse{User: protoUser(&user)})
	response.Header().Add("Set-Cookie", cookie.String())
	return response, nil
}
