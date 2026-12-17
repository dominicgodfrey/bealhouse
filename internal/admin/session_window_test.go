package admin

import (
	"errors"
	"testing"
	"time"
)

// The window a console session lives in (SEC-7): it ends after a month with no
// use, and three months after sign-in whatever happens in between. Each test
// writes the row as the old year-long policy left it — an expiry far in the
// future — because sessions opened before the change are still in the table,
// and they must answer to the new numbers rather than to the expiry they were
// written with.

func TestTheSessionWindowIsAMonthIdleAndThreeMonthsInAll(t *testing.T) {
	if SessionLifetime != 30*24*time.Hour {
		t.Errorf("idle window %v, want 30 days (decisions log, SEC-7)", SessionLifetime)
	}
	if SessionCeiling != 90*24*time.Hour {
		t.Errorf("ceiling %v, want 90 days (decisions log, SEC-7)", SessionCeiling)
	}
}

// A phone left in a drawer for a month is signed out, even though the row was
// written with a year's expiry.
func TestASessionIdleForAMonthEnds(t *testing.T) {
	ctx, console, q, pool := setup(t)
	u := makeUser(t, ctx, q, pool)
	pk := makePasskey(t, ctx, q, u.ID, "Phone")

	s := signIn(t, ctx, q, u.ID, pk)
	if _, err := pool.Exec(ctx, `
		UPDATE user_sessions
		SET created_at   = now() - interval '31 days',
		    last_seen_at = now() - interval '31 days',
		    expires_at   = now() + interval '300 days'
		WHERE token_hash = $1`, hashToken(s.Token)); err != nil {
		t.Fatalf("ageing the session: %v", err)
	}

	if _, err := console.Authenticate(ctx, s.Token); !errors.Is(err, ErrDenied) {
		t.Fatalf("error %v, want ErrDenied for a session idle a month", err)
	}

	devices, err := console.Devices(ctx, u.ID, s.Token)
	if err != nil {
		t.Fatalf("listing devices: %v", err)
	}
	if len(devices) != 0 {
		t.Errorf("the device list still shows %d session(s) that can no longer sign anything in", len(devices))
	}
}

// A session used every day still ends three months after the Face ID that
// opened it.
func TestASessionUsedDailyEndsThreeMonthsAfterSignIn(t *testing.T) {
	ctx, console, q, pool := setup(t)
	u := makeUser(t, ctx, q, pool)
	pk := makePasskey(t, ctx, q, u.ID, "Phone")

	s := signIn(t, ctx, q, u.ID, pk)
	if _, err := pool.Exec(ctx, `
		UPDATE user_sessions
		SET created_at   = now() - interval '91 days',
		    last_seen_at = now() - interval '1 minute',
		    expires_at   = now() + interval '200 days'
		WHERE token_hash = $1`, hashToken(s.Token)); err != nil {
		t.Fatalf("ageing the session: %v", err)
	}

	if _, err := console.Authenticate(ctx, s.Token); !errors.Is(err, ErrDenied) {
		t.Fatalf("error %v, want ErrDenied for a session past its ceiling", err)
	}
}

// Rolling the expiry forward is reported to the caller, with the new expiry, so
// the cookie can be rolled with it. Otherwise the browser drops the cookie a
// month after sign-in however much the phone is used.
func TestAuthenticateReportsWhenTheSessionRolledForward(t *testing.T) {
	ctx, console, q, pool := setup(t)
	u := makeUser(t, ctx, q, pool)
	pk := makePasskey(t, ctx, q, u.ID, "Phone")

	s := signIn(t, ctx, q, u.ID, pk)

	// Just opened: nothing to roll.
	id, err := console.Authenticate(ctx, s.Token)
	if err != nil {
		t.Fatalf("authenticating: %v", err)
	}
	if id.Renewed {
		t.Error("a session seen a moment ago was reported as rolled forward")
	}

	if _, err := pool.Exec(ctx, `
		UPDATE user_sessions
		SET created_at   = now() - interval '10 days',
		    last_seen_at = now() - interval '2 hours',
		    expires_at   = now() + interval '1 day'
		WHERE token_hash = $1`, hashToken(s.Token)); err != nil {
		t.Fatalf("ageing the session: %v", err)
	}

	id, err = console.Authenticate(ctx, s.Token)
	if err != nil {
		t.Fatalf("authenticating: %v", err)
	}
	if !id.Renewed {
		t.Fatal("a session last seen two hours ago was not reported as rolled forward")
	}
	if got := time.Until(id.ExpiresAt); got < SessionLifetime-time.Hour || got > SessionLifetime+time.Hour {
		t.Errorf("reported expiry is %v away, want about %v", got, SessionLifetime)
	}

	// Close to the ceiling, the roll stops at it.
	if _, err := pool.Exec(ctx, `
		UPDATE user_sessions
		SET created_at   = now() - interval '80 days',
		    last_seen_at = now() - interval '2 hours'
		WHERE token_hash = $1`, hashToken(s.Token)); err != nil {
		t.Fatalf("ageing the session: %v", err)
	}
	id, err = console.Authenticate(ctx, s.Token)
	if err != nil {
		t.Fatalf("authenticating: %v", err)
	}
	if got := time.Until(id.ExpiresAt); got > 10*24*time.Hour+time.Hour || got < 10*24*time.Hour-time.Hour {
		t.Errorf("reported expiry is %v away, want about ten days (the ceiling)", got)
	}
}
