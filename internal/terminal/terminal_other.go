//go:build !linux && !darwin && !windows

package terminal

import "os/exec"

// The terminal list is written per platform the app ships on; these are the platforms it is
// built on but not shipped to. There is no list to search here, and inventing one would be
// the guess the other files refuse: a program named in a list that this machine may not have
// is exactly the "window flashed an error" case startupWindow exists to catch. So the answer
// is the one the package already has for "no terminal found", which the window renders as
// the sentence telling somebody what to install.

// resolve reports no terminal.
func resolve() (string, string, error) { return "", "", ErrNoTerminal }

// command reports no terminal.
func command(string) (*exec.Cmd, error) { return nil, ErrNoTerminal }
