//go:build windows

package tty

import "os"

// openTerminal opens the console directly, bypassing redirected standard
// handles. CONIN$ needs read/write access so its console mode can be changed
// (echo off for passwords).
func openTerminal() (in, out *os.File, err error) {
	in, err = os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	out, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		in.Close()
		return nil, nil, err
	}
	return in, out, nil
}
