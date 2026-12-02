package cred

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOneCredentialPerKeyAndTheMadeHookSeesItBeforeUse(t *testing.T) {
	var made []string
	set := NewSet(Hooks{Made: func(_ context.Context, c *Cred) error { made = append(made, c.ID); return nil }})
	ctx := With(t.Context(), set)
	if From(t.Context()) != nil || From(ctx) != set {
		t.Fatal("From finds the set only in the context it was put in")
	}
	var calls atomic.Int32
	make := func(context.Context) (*Cred, error) {
		return &Cred{ID: "lease-" + string(rune('a'+calls.Add(1)-1)), Data: []byte(`{"u":"x"}`)}, nil
	}
	var wg sync.WaitGroup
	got := make2(8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := From(ctx).Get(ctx, "db/creds/app", make)
			if err != nil {
				t.Error(err)
				return
			}
			got[i] = c.ID
		}()
	}
	wg.Wait()
	for _, id := range got {
		if id != "lease-a" {
			t.Fatalf("ids %v: eight uses of one key made %d credentials", got, calls.Load())
		}
	}
	if c, _ := set.Get(ctx, "db/creds/other", make); c.ID != "lease-b" || len(made) != 2 || made[0] != "lease-a" || made[1] != "lease-b" {
		t.Errorf("made %v", made)
	}
	if len(set.Made()) != 2 {
		t.Errorf("Made = %v", set.Made())
	}
}

func make2(n int) []string { return make([]string, n) }

func TestAFailureToMakeIsNotRemembered(t *testing.T) {
	set := NewSet(Hooks{})
	var tries int
	mk := func(context.Context) (*Cred, error) {
		tries++
		if tries == 1 {
			return nil, errors.New("denied")
		}
		return &Cred{ID: "ok"}, nil
	}
	if _, err := set.Get(t.Context(), "k", mk); err == nil {
		t.Fatal("no error")
	}
	if c, err := set.Get(t.Context(), "k", mk); err != nil || c.ID != "ok" {
		t.Errorf("%v %v", c, err)
	}
	if len(set.Made()) != 1 {
		t.Errorf("a failed make counted: %v", set.Made())
	}
}

func TestAMadeHookThatFailsRevokesTheCredentialAndGivesNoUse(t *testing.T) {
	var revoked bool
	set := NewSet(Hooks{Made: func(context.Context, *Cred) error { return errors.New("the history couldn't be written") }})
	_, err := set.Get(t.Context(), "k", func(context.Context) (*Cred, error) {
		return &Cred{ID: "x", Revoke: func(context.Context) error { revoked = true; return nil }}, nil
	})
	if err == nil || !revoked || len(set.Made()) != 0 {
		t.Errorf("err %v, revoked %v, made %v", err, revoked, set.Made())
	}
}

func TestValuesAreWhatMakesTheCredentialWorkNotWhoItIsForOrWhatKindItIs(t *testing.T) {
	c := &Cred{Data: []byte(`{"username":"v-app-1-long-name","password":"hunter2-hunter2","secret_key":"abcdefghij","port":5432,"big":123456789,"count":12345,"key_type":"otp-long-type","ip":"127.0.0.1-ish","short":"abc","seven":"1234567","flag":true,"nested":{"x":"yyyyyyyyyy"}}`)}
	got := c.Values()
	slices.Sort(got)
	if want := []string{"123456789", "abcdefghij", "hunter2-hunter2"}; !slices.Equal(got, want) {
		t.Errorf("Values() = %v, want %v", got, want)
	}
	if (&Cred{Data: []byte(`not json`)}).Values() != nil {
		t.Error("values from a document that isn't JSON")
	}
}
