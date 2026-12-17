package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Xvfb is a virtual screen for Chromium to draw a window on, so the
// browser runs as a person's does rather than headless.
type Xvfb struct {
	// Display is the X display, such as ":99".
	Display string
	cmd     *exec.Cmd
	done    chan struct{}
}

// StartXvfb starts the Xvfb binary at path on display :n, with a screen of
// width by height, not listening on TCP, and waits until the
// socket is there.
func StartXvfb(ctx context.Context, path string, n, width, height int) (*Xvfb, error) {
	if width <= 0 || height <= 0 {
		return nil, errors.New("xvfb: the screen needs a size")
	}
	display := fmt.Sprintf(":%d", n)
	cmd := exec.Command(path, display, "-screen", "0", fmt.Sprintf("%dx%dx24", width, height), "-nolisten", "tcp")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting xvfb: %w", err)
	}
	x := &Xvfb{Display: display, cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(x.done) }()
	// X servers always put their socket here, whatever TMPDIR says.
	sock := filepath.Join("/tmp/.X11-unix", fmt.Sprintf("X%d", n))
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(sock); err == nil {
			return x, nil
		}
		select {
		case <-x.done:
			return nil, errors.New("xvfb exited before its screen was ready")
		case <-ctx.Done():
			x.Stop()
			return nil, fmt.Errorf("xvfb: waiting for the screen: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// Stop ends Xvfb.
func (x *Xvfb) Stop() {
	if x == nil || x.cmd.Process == nil {
		return
	}
	_ = x.cmd.Process.Kill()
	<-x.done
}
