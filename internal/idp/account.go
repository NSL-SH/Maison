package idp

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// The owner account and the browser sessions signed into it.

const (
	bcryptCost  = 12
	minPassword = 10
	maxPassword = 72 // bcrypt reads no further
	cookieName  = "maison_session"
	csrfCookie  = "maison_csrf"
)

var validUsername = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)

// ErrInput is a value refused as given (a username, a password too short, …).
var ErrInput = errors.New("invalid input")

func inputErr(msg string) error { return &inputError{msg} }

type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }
func (e *inputError) Unwrap() error { return ErrInput }

// dummyHash keeps a wrong username as slow as a wrong password.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("maison-not-a-password"), bcryptCost)

func checkPassword(pw string) error {
	switch {
	case len(pw) < minPassword:
		return inputErr("the password must be at least 10 characters long")
	case len(pw) > maxPassword:
		return inputErr("the password must be at most 72 bytes long")
	}
	return nil
}

// SetOwnerPassword sets the owner's password, creating the owner when there is
// none yet (username is then required; otherwise it may be empty, or rename).
// Every session ends: whoever held one no longer knows the password.
func (p *IdP) SetOwnerPassword(username, password string) error {
	username = strings.TrimSpace(username)
	if err := checkPassword(password); err != nil {
		return err
	}
	if username != "" && !validUsername.MatchString(username) {
		return inputErr("the username may hold letters, digits and . _ @ - (64 at most)")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return err
	}
	p.mu.Lock()
	created := p.st.Owner == nil
	if created {
		if username == "" {
			p.mu.Unlock()
			return inputErr("there is no owner yet: give the username to create")
		}
		p.st.Owner = &Owner{Sub: randomHex(16)}
	}
	o := p.st.Owner
	if username != "" {
		o.Username = username
	}
	o.Hash = string(hash)
	o.Changed = time.Now().UTC()
	if err := p.saveState(); err != nil {
		p.mu.Unlock()
		return err
	}
	p.setupCode = ""
	ended := p.endAllLocked("")
	ready := p.st.Issuer != ""
	p.mu.Unlock()
	p.backchannel(ended)
	if created && ready {
		p.fireReady(false)
	}
	return nil
}

// SetProfile changes the owner's display name and e-mail.
func (p *IdP) SetProfile(name, email string) error {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if len(name) > 128 || len(email) > 254 {
		return inputErr("too long")
	}
	if email != "" && (!strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n<>")) {
		return inputErr("that is not an e-mail address")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st.Owner == nil {
		return errors.New("there is no owner yet")
	}
	p.st.Owner.Name, p.st.Owner.Email = name, email
	return p.saveState()
}

// authenticate checks the owner's credentials. Constant work whether the username
// or the password is wrong.
func (p *IdP) authenticate(username, password string) bool {
	p.mu.Lock()
	o := p.st.Owner
	var hash []byte
	ok := o != nil && strings.EqualFold(strings.TrimSpace(username), o.Username)
	if ok {
		hash = []byte(o.Hash)
	} else {
		hash = dummyHash
	}
	p.mu.Unlock()
	err := bcrypt.CompareHashAndPassword(hash, []byte(password))
	return ok && err == nil
}

// ownerCopy returns a copy of the owner, or nil.
func (p *IdP) ownerCopy() *Owner {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st.Owner == nil {
		return nil
	}
	o := *p.st.Owner
	return &o
}

// --- sessions ----------------------------------------------------------------

// newSession signs the browser in: a fresh random cookie, of which only the hash
// is kept.
func (p *IdP) newSession(w http.ResponseWriter, r *http.Request, remember bool) *Session {
	id := randomToken()
	now := time.Now().UTC()
	p.mu.Lock()
	s := &Session{IDHash: sha(id), SID: randomHex(16), AuthTime: now, Created: now, LastSeen: now, Remember: remember}
	if p.st.Owner != nil {
		s.Sub = p.st.Owner.Sub
	}
	p.sessions[s.IDHash] = s
	p.saveSessions()
	p.mu.Unlock()
	c := &http.Cookie{Name: cookieName, Value: id, Path: "/", HttpOnly: true, Secure: scheme(r) == "https", SameSite: http.SameSiteLaxMode}
	if remember {
		c.MaxAge = int(rememberTTL / time.Second)
	}
	http.SetCookie(w, c)
	return s
}

// Session returns the browser's live session, or nil. A session outlives neither
// the owner it was opened for nor its sliding window; touching it slides that.
func (p *IdP) Session(r *http.Request) *Session {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	h := sha(c.Value)
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[h]
	if s == nil {
		return nil
	}
	now := time.Now().UTC()
	if s.expired(now) || p.st.Owner == nil || s.Sub != p.st.Owner.Sub {
		delete(p.sessions, h)
		p.saveSessions()
		return nil
	}
	s.LastSeen = now
	if now.Sub(p.persisted) > lastSeenPersist {
		p.saveSessions()
	}
	cp := *s
	return &cp
}

// addClient records that the session signed into a relying party.
func (p *IdP) addClient(idHash, clientID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[idHash]
	if s == nil {
		return
	}
	for _, c := range s.Clients {
		if c == clientID {
			return
		}
	}
	s.Clients = append(s.Clients, clientID)
	p.saveSessions()
}

// endSession signs the browser out here and, through back-channel logout, of every
// app it signed into.
func (p *IdP) endSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		p.mu.Lock()
		s := p.sessions[sha(c.Value)]
		var ended []*Session
		if s != nil {
			delete(p.sessions, s.IDHash)
			p.saveSessions()
			ended = []*Session{s}
		}
		p.mu.Unlock()
		p.backchannel(ended)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: scheme(r) == "https", SameSite: http.SameSiteLaxMode})
}

// EndAll signs every browser out (`maison auth sign-out`), except keep (an IdHash,
// "" for none).
func (p *IdP) EndAll() int {
	p.mu.Lock()
	ended := p.endAllLocked("")
	p.mu.Unlock()
	p.backchannel(ended)
	return len(ended)
}

// endAllLocked removes every session but keep and returns them; p.mu held.
func (p *IdP) endAllLocked(keep string) []*Session {
	var ended []*Session
	for h, s := range p.sessions {
		if h == keep {
			continue
		}
		ended = append(ended, s)
		delete(p.sessions, h)
	}
	if len(ended) > 0 {
		p.saveSessions()
	}
	return ended
}

// --- CSRF for the provider's own forms ----------------------------------------

// csrfToken returns the browser's form token, setting the cookie when it has none
// (double-submit: the form field must equal the cookie).
func csrfToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(csrfCookie); err == nil && len(c.Value) >= 32 {
		return c.Value
	}
	v := randomToken()
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: v, Path: Prefix, HttpOnly: true, Secure: scheme(r) == "https", SameSite: http.SameSiteStrictMode})
	return v
}

func csrfOK(r *http.Request) bool {
	c, err := r.Cookie(csrfCookie)
	if err != nil || len(c.Value) < 32 {
		return false
	}
	return equalHash(sha(c.Value), r.PostFormValue("csrf"))
}
