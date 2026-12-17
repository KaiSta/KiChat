//go:build !windows

package tools

// The Unix half of running a command: which shell interprets one line.
//
// Stopping the command and everything it started used to live here as well, in a third copy
// of the two helpers internal/runtime and internal/images carried. That is now
// internal/proc, which is where the process group and the tree kill went — this file is
// only the platform decision that belongs to a tool, because it is the one the card shows.

import (
	"os"
	"path/filepath"
	"runtime"
)

// shellCommand is what interprets one line here.
//
// /bin/sh rather than $SHELL, bash or zsh, and the reason is reviewability rather than
// taste: this app's users ask for commands like `make check` and `go test ./...`, whose
// meaning is defined by POSIX sh — `set -e`, `&&`, a pipe. A developer's interactive shell
// brings aliases, history expansion, `**` globbing and `setopt` behaviour that a model
// cannot know and a user cannot see, which is the opposite of a line somebody is being asked
// to approve. A command that genuinely needs another shell can ask for it by name:
// `bash -c "…"` is itself a line this shell runs.
// An elevated line also gets a sudo function that always passes -A, so plain `sudo` uses
// SUDO_ASKPASS on every sudo version rather than only the ones that understand
// SUDO_ASKPASS_REQUIRE. The function shadows the program for that line only.
func shellCommand(line string, elevate bool) (string, []string) {
	if elevate {
		line = `sudo() { command sudo -A "$@"; }; ` + line
	}
	return "/bin/sh", []string{"-c", line}
}

// shellLabel names that shell on the confirmation card, so the person reading the question
// knows what will interpret the line.
func shellLabel() string { return "/bin/sh -c" }

// elevationSupported reports whether a command can ask for administrator rights here.
// Unix can: sudo is given a graphical askpass helper below. It is a variable so a test can
// exercise the refusal path on a Unix machine, where the real answer is true.
var elevationSupported = func() bool { return true }

// elevationAskpass prepares the helper sudo runs to get a password, and the environment
// that points sudo at it. The password goes straight from the dialog to sudo; this app
// never sees it and stores nothing.
func elevationAskpass() ([]string, func(), error) {
	dir, err := os.MkdirTemp("", "kichat-askpass-")
	if err != nil {
		return nil, func() {}, err
	}
	script := linuxAskpassScript
	if runtime.GOOS == "darwin" {
		script = darwinAskpassScript
	}
	path := filepath.Join(dir, "askpass.sh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	return []string{"SUDO_ASKPASS=" + path}, cleanup, nil
}

// linuxAskpassScript picks the first password dialog this desktop has. A missing dialog
// fails with a sentence sudo passes back, which is readable in the command result.
const linuxAskpassScript = `#!/bin/sh
prompt="$1"
if command -v zenity >/dev/null 2>&1; then
  exec zenity --password --title="KiChat" 2>/dev/null
fi
if command -v kdialog >/dev/null 2>&1; then
  exec kdialog --password "$prompt"
fi
if command -v yad >/dev/null 2>&1; then
  exec yad --entry --hide-text --title="KiChat" --text="$prompt"
fi
if command -v ssh-askpass >/dev/null 2>&1; then
  exec ssh-askpass "$prompt"
fi
for p in /usr/lib/ssh/x11-ssh-askpass /usr/libexec/openssh/gnome-ssh-askpass /usr/libexec/askpass/ksshaskpass; do
  if [ -x "$p" ]; then exec "$p" "$prompt"; fi
done
echo "KiChat: no graphical password prompt found (install zenity or kdialog)" >&2
exit 1
`

const darwinAskpassScript = `#!/bin/sh
prompt="$1"
escaped=$(printf '%s' "$prompt" | sed 's/\\/\\\\/g; s/"/\\"/g')
exec osascript -e "display dialog \"$escaped\" with hidden answer default answer \"\" buttons {\"Cancel\", \"OK\"} default button \"OK\"" -e 'text returned of result'
`
