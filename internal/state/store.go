// Package state manages ~/.pgadmin-cli: config, session, plans, audit log and the write guard.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Store struct{ Dir string }

func Open() (*Store, error) {
	dir := os.Getenv("PGADMIN_CLI_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("cannot determine home directory: %w", err)
		}
		dir = filepath.Join(home, ".pgadmin-cli")
	}
	if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o700); err != nil {
		return nil, fmt.Errorf("create state dir %s: %w", dir, err)
	}
	_ = os.Chmod(dir, 0o700)
	return &Store{Dir: dir}, nil
}

func (s *Store) path(name string) string { return filepath.Join(s.Dir, name) }

// ReadJSON loads name into v. It returns os.ErrNotExist when the file is missing.
func (s *Store) ReadJSON(name string, v any) error {
	b, err := os.ReadFile(s.path(name))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("corrupt %s: %w", s.path(name), err)
	}
	return nil
}

// WriteJSON writes v atomically with 0600 permissions.
func (s *Store) WriteJSON(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	p := s.path(name)
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (s *Store) Remove(name string) error {
	err := os.Remove(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) Exists(name string) bool {
	_, err := os.Stat(s.path(name))
	return err == nil
}

// Lock serialises pgAdmin access between concurrent pgadmin-cli processes:
// pgAdmin keeps Query Tool state in the HTTP session, and parallel requests on
// one session overwrite each other's transactions.
func (s *Store) Lock(timeout time.Duration) (func(), error) {
	return s.lockFile(".lock", timeout)
}

func (s *Store) lockFile(name string, timeout time.Duration) (func(), error) {
	f, err := os.OpenFile(s.path(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err = tryLock(f)
		if err == nil {
			return func() { _ = unlockFile(f); f.Close() }, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another pgadmin-cli process is busy (waited %s)", timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type Config struct {
	URL       string `json:"url,omitempty"`
	Email     string `json:"email,omitempty"`
	Insecure  bool   `json:"insecure,omitempty"`
	NoProxy   bool   `json:"no_proxy,omitempty"`
	DefaultDB string `json:"default_db,omitempty"`
}

func (s *Store) LoadConfig() (*Config, error) {
	var c Config
	if err := s.ReadJSON("config.json", &c); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &c, nil
}

func (s *Store) SaveConfig(c *Config) error { return s.WriteJSON("config.json", c) }

// AppendAudit appends one JSON line to audit.log.
func (s *Store) AppendAudit(entry map[string]any) error {
	entry["time"] = time.Now().Format(time.RFC3339)
	if u, err := os.UserHomeDir(); err == nil {
		entry["os_home"] = u
	}
	if name := OSUser(); name != "" {
		entry["os_user"] = name
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path("audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// OSUser returns the login name of the current OS user ($USER, or %USERNAME% on Windows).
func OSUser() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return os.Getenv("USERNAME")
}

func (s *Store) AuditPath() string { return s.path("audit.log") }

func (s *Store) PlanFile(id string) string { return filepath.Join("plans", id+".json") }

func (s *Store) PlanIDs() ([]string, error) {
	entries, err := os.ReadDir(s.path("plans"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if n := e.Name(); filepath.Ext(n) == ".json" {
			ids = append(ids, n[:len(n)-5])
		}
	}
	return ids, nil
}
