package state

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"os"
	"sort"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	MaxPassFailures = 3
	LockoutDuration = 5 * time.Minute
)

type argonParams struct {
	Time    uint32 `json:"t"`
	Memory  uint32 `json:"m"`
	Threads uint8  `json:"p"`
}

// Guard holds the write passphrase hash, failure counter and locked databases.
type Guard struct {
	KDF         string      `json:"kdf,omitempty"`
	Params      argonParams `json:"params,omitempty"`
	Salt        string      `json:"salt,omitempty"`
	Hash        string      `json:"hash,omitempty"`
	Failures    int         `json:"failures"`
	LockedUntil time.Time   `json:"locked_until,omitempty"`
	LockedDBs   []string    `json:"locked_dbs,omitempty"`
}

func (s *Store) LoadGuard() (*Guard, error) {
	var g Guard
	if err := s.ReadJSON("guard.json", &g); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &g, nil
}

// There is deliberately no plain SaveGuard: every write goes through UpdateGuard.

// UpdateGuard reloads guard.json, applies fn and saves the result while holding a
// dedicated file lock, so concurrent commands (lock, approve, unlock) never write
// back a stale copy. When fn returns an error nothing is saved.
func (s *Store) UpdateGuard(fn func(g *Guard) error) (*Guard, error) {
	unlock, err := s.lockFile(".guard.lock", 10*time.Second)
	if err != nil {
		return nil, err
	}
	defer unlock()
	g, err := s.LoadGuard()
	if err != nil {
		return nil, err
	}
	if err := fn(g); err != nil {
		return nil, err
	}
	if err := s.WriteJSON("guard.json", g); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *Guard) Initialized() bool { return g.Hash != "" && g.Salt != "" }

func (g *Guard) SetPassphrase(p string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	g.KDF = "argon2id"
	g.Params = argonParams{Time: 3, Memory: 64 * 1024, Threads: 2}
	g.Salt = base64.StdEncoding.EncodeToString(salt)
	g.Hash = base64.StdEncoding.EncodeToString(argon2.IDKey([]byte(p), salt, g.Params.Time, g.Params.Memory, g.Params.Threads, 32))
	g.Failures, g.LockedUntil = 0, time.Time{}
	return nil
}

func (g *Guard) Verify(p string) bool {
	salt, err1 := base64.StdEncoding.DecodeString(g.Salt)
	want, err2 := base64.StdEncoding.DecodeString(g.Hash)
	if err1 != nil || err2 != nil || g.KDF != "argon2id" {
		return false
	}
	got := argon2.IDKey([]byte(p), salt, g.Params.Time, g.Params.Memory, g.Params.Threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// LockedOut reports whether passphrase entry is temporarily blocked.
func (g *Guard) LockedOut() (bool, time.Duration) {
	if g.LockedUntil.IsZero() {
		return false, 0
	}
	if d := time.Until(g.LockedUntil); d > 0 {
		return true, d
	}
	return false, 0
}

// RecordFailure increments the failure counter; returns true when the lockout is triggered.
func (g *Guard) RecordFailure() bool {
	g.Failures++
	if g.Failures >= MaxPassFailures {
		g.Failures = 0
		g.LockedUntil = time.Now().Add(LockoutDuration)
		return true
	}
	return false
}

func (g *Guard) RecordSuccess() { g.Failures, g.LockedUntil = 0, time.Time{} }

func (g *Guard) IsLocked(target string) bool {
	for _, d := range g.LockedDBs {
		if d == target {
			return true
		}
	}
	return false
}

func (g *Guard) SetLocked(target string, locked bool) {
	out := g.LockedDBs[:0]
	for _, d := range g.LockedDBs {
		if d != target {
			out = append(out, d)
		}
	}
	if locked {
		out = append(out, target)
	}
	sort.Strings(out)
	g.LockedDBs = out
}
