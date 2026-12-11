// Package tty reads human input from the controlling terminal only (never stdin,
// flags or environment), so an automated caller cannot answer on a human's behalf.
package tty

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

var ErrNoTTY = errors.New("no interactive terminal available")

// ErrCanceled is returned when a prompt is aborted (Ctrl-C cancels the context).
var ErrCanceled = errors.New("input canceled")

type TTY struct {
	f *os.File
}

// Open opens the controlling terminal. It fails for processes without one
// (agents, CI, pipes), and also when stdin is not a terminal.
func Open() (*TTY, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return nil, ErrNoTTY
	}
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, ErrNoTTY
	}
	if !term.IsTerminal(int(f.Fd())) {
		f.Close()
		return nil, ErrNoTTY
	}
	return &TTY{f: f}, nil
}

// Available reports whether Open would succeed.
func Available() bool {
	t, err := Open()
	if err != nil {
		return false
	}
	t.Close()
	return true
}

func (t *TTY) Close() { t.f.Close() }

func (t *TTY) Printf(format string, a ...any) { fmt.Fprintf(t.f, format, a...) }

// Prompt reads one line. It reads byte by byte (no buffering) so that input
// typed ahead for a following Password call is not swallowed. It returns
// ErrCanceled as soon as ctx is done (Ctrl-C), without waiting for Enter.
func (t *TTY) Prompt(ctx context.Context, msg string) (string, error) {
	if ctx.Err() != nil {
		return "", ErrCanceled
	}
	fmt.Fprint(t.f, msg)
	s, err := t.await(ctx, nil, t.readLine)
	if errors.Is(err, ErrCanceled) {
		fmt.Fprintln(t.f)
	}
	return s, err
}

func (t *TTY) readLine() (string, error) {
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := t.f.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			line = append(line, buf[0])
		}
		if err != nil {
			if len(line) == 0 {
				return "", err
			}
			break
		}
	}
	return strings.TrimRight(string(line), "\r"), nil
}

// Password reads a line without echo. On cancellation the terminal state is
// restored before returning, so echo is never left switched off.
func (t *TTY) Password(ctx context.Context, msg string) (string, error) {
	if ctx.Err() != nil {
		return "", ErrCanceled
	}
	fd := int(t.f.Fd())
	saved, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	fmt.Fprint(t.f, msg)
	s, err := t.await(ctx, saved, func() (string, error) {
		b, err := term.ReadPassword(fd)
		return string(b), err
	})
	fmt.Fprintln(t.f)
	return s, err
}

// await runs read in the background and gives up when ctx is done. The
// abandoned read stays blocked on the terminal; callers stop prompting after a
// cancellation, and the process exits shortly afterwards.
func (t *TTY) await(ctx context.Context, restore *term.State, read func() (string, error)) (string, error) {
	type result struct {
		s   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := read()
		ch <- result{s, err}
	}()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-ctx.Done():
		if restore != nil {
			_ = term.Restore(int(t.f.Fd()), restore)
		}
		return "", ErrCanceled
	}
}
