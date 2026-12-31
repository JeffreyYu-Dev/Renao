package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	// Waits between checks while the server or the keychain can't be reached.
	// Each one is twice as long as the last.
	firstRetry = 5 * time.Second
	maxRetry   = 5 * time.Minute
)

// State is whether someone is signed in.
type State int

const (
	// Unavailable means there's no telling yet: the server or the keychain
	// couldn't be reached.
	Unavailable State = iota
	SignedOut
	SigningIn
	SignedIn
)

// Failure is why a sign-in didn't finish.
type Failure int

const (
	NoFailure Failure = iota
	Cancelled
	EmailNotVerified
	TimedOut
	OtherFailure
)

// Status is who is signed in, and how the last sign-in went.
type Status struct {
	State State
	// User is set for SignedIn, and for Unavailable if they were known before.
	User User
	// Failure is kept until the next sign-in or sign-out.
	Failure Failure
}

// Account keeps track of who is signed in, and tells everyone who watches. It is
// safe for concurrent use.
type Account struct {
	client     *Client
	firstRetry time.Duration

	// closing ends when the Account is closed. Sign-ins run on it because they
	// go on after the call that started them.
	closing context.Context
	cancel  context.CancelFunc

	// changing is held while a sign-in starts or someone signs out.
	changing sync.Mutex
	// stopSignIn cancels the last sign-in and waits for it to end.
	stopSignIn func()

	mu        sync.Mutex
	session   Status // as if no sign-in was under way
	signingIn bool
	changed   chan struct{} // closed and replaced at every change
}

// NewAccount returns an Account for client.
func NewAccount(client *Client) *Account {
	closing, cancel := context.WithCancel(context.Background())
	return &Account{
		client:     client,
		firstRetry: firstRetry,
		closing:    closing,
		cancel:     cancel,
		stopSignIn: func() {},
		changed:    make(chan struct{}),
	}
}

// Close ends any sign-in and every Watch.
func (a *Account) Close() { a.cancel() }

// StartSignIn returns the page where the person signs in, and waits for them in
// the background. It replaces a sign-in that's still under way.
func (a *Account) StartSignIn(provider string) (page string, err error) {
	a.changing.Lock()
	defer a.changing.Unlock()
	a.stopSignIn()

	ctx, cancel := context.WithCancel(a.closing)
	done := make(chan struct{})
	a.stopSignIn = func() {
		cancel()
		<-done
	}
	a.update(func() {
		a.signingIn = true
		a.session.Failure = NoFailure
	})

	pages, failed := make(chan string, 1), make(chan error, 1)
	go func() {
		defer close(done)
		defer cancel()
		err := a.client.SignIn(ctx, provider, func(page string) error {
			pages <- page
			return nil
		})
		failed <- err
		a.finishSignIn(ctx, err)
	}()
	select {
	case page := <-pages:
		return page, nil
	case err := <-failed:
		return "", err
	}
}

// finishSignIn records how a sign-in went. If it was cancelled, whoever did that
// decides what comes next.
func (a *Account) finishSignIn(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Warn("sign-in didn't finish", "err", err)
	} else {
		a.update(func() { a.session = Status{} }) // it may be someone else now
	}
	a.check(ctx)
	a.update(func() {
		a.signingIn = false
		a.session.Failure = failureOf(err)
	})
}

func failureOf(err error) Failure {
	switch {
	case err == nil:
		return NoFailure
	case errors.Is(err, ErrCancelled):
		return Cancelled
	case errors.Is(err, ErrEmailNotVerified):
		return EmailNotVerified
	case errors.Is(err, ErrTimedOut):
		return TimedOut
	default:
		return OtherFailure
	}
}

// SignOut signs this computer out, and stops a sign-in that's under way.
// endedOnServer is false if the server couldn't be told.
func (a *Account) SignOut(ctx context.Context) (endedOnServer bool, err error) {
	a.changing.Lock()
	defer a.changing.Unlock()
	a.stopSignIn()

	err = a.client.SignOut(ctx)
	switch {
	case err == nil, errors.Is(err, ErrSignedOut):
		endedOnServer = true
	case errors.Is(err, ErrServerNotTold):
		slog.Warn("sign out", "err", err)
	default:
		a.update(func() { a.signingIn = false })
		return false, err
	}
	a.update(func() {
		a.signingIn = false
		a.session = Status{State: SignedOut}
	})
	return endedOnServer, nil
}

// AccessToken returns a token for calling the server.
func (a *Account) AccessToken(ctx context.Context) (string, error) {
	_, changed := a.status()
	token, err := a.client.AccessToken(ctx)
	if errors.Is(err, ErrSignedOut) {
		a.learn(changed, Status{State: SignedOut})
	}
	return token, err
}

// Forget says that the server refused token, so that AccessToken gets a new one. If
// that's not the one in use, nothing changes.
func (a *Account) Forget(token string) { a.client.forget(token) }

// Watch checks who is signed in, sends that, and sends it again whenever it
// changes. A slow reader misses what happened in between, but always gets the
// latest. The channel closes when ctx ends or the Account is closed.
func (a *Account) Watch(ctx context.Context) <-chan Status {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.closing, cancel)
	statuses := make(chan Status)
	go func() {
		defer close(statuses)
		defer cancel()
		defer stop()
		if status, _ := a.status(); status.State != SigningIn {
			a.check(ctx)
		}
		a.sendChanges(ctx, statuses)
	}()
	return statuses
}

func (a *Account) sendChanges(ctx context.Context, statuses chan<- Status) {
	var last *Status
	wait := a.firstRetry
	for {
		status, changed := a.status()

		// A nil channel is never ready, so these only happen when needed.
		var send chan<- Status
		if last == nil || *last != status {
			send = statuses
		}
		var retry <-chan time.Time
		if status.State == Unavailable {
			retry = time.After(wait)
		} else {
			wait = a.firstRetry
		}

		select {
		case <-ctx.Done():
			return
		case send <- status:
			last = &status
		case <-changed:
		case <-retry:
			a.check(ctx)
			wait = min(2*wait, maxRetry)
		}
	}
}

// check asks the server who is signed in.
func (a *Account) check(ctx context.Context) {
	_, changed := a.status()
	user, err := a.client.Me(ctx)
	switch {
	case ctx.Err() != nil:
		return
	case err == nil:
		a.learn(changed, Status{State: SignedIn, User: user})
	case errors.Is(err, ErrSignedOut):
		a.learn(changed, Status{State: SignedOut})
	default:
		slog.Warn("can't check who is signed in", "err", err)
		a.learn(changed, Status{State: Unavailable})
	}
}

// learn records what the server said. If something changed since it was asked,
// the answer may be out of date, and is dropped.
func (a *Account) learn(asked <-chan struct{}, session Status) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.changed != asked {
		return
	}
	if session.State == Unavailable {
		session.User = a.session.User
	}
	session.Failure = a.session.Failure
	a.session = session
	a.wake()
}

// update makes a change and wakes up everyone who watches.
func (a *Account) update(change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change()
	a.wake()
}

// wake tells everyone who watches to look again. The caller holds a.mu.
func (a *Account) wake() {
	close(a.changed)
	a.changed = make(chan struct{})
}

// status returns the current status, and a channel that closes when it changes.
func (a *Account) status() (Status, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.signingIn {
		return Status{State: SigningIn}, a.changed
	}
	return a.session, a.changed
}
