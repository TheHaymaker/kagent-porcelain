package setupbrowser

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestLaunchFlagsDontSayAutomated(t *testing.T) {
	for _, display := range []string{"", ":99"} {
		f := launchFlags(Config{Display: display})
		if f["enable-automation"] != false || f["disable-blink-features"] != "AutomationControlled" {
			t.Errorf("display %q: the browser says it is automated: %v", display, f)
		}
		if f["disable-component-update"] != true {
			t.Errorf("display %q: Chrome would fetch its own updates", display)
		}
		if f["incognito"] != true {
			t.Errorf("display %q: not incognito", display)
		}
		_, set := f["headless"]
		if display == "" && set {
			t.Errorf("no display: headless was changed: %v", f["headless"])
		}
		if display != "" && f["headless"] != false {
			t.Errorf("with a display the browser is still headless")
		}
	}
}

func TestXvfb(t *testing.T) {
	path, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Skip("no Xvfb here")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	x, err := StartXvfb(ctx, path, 97, 640, 480)
	if err != nil {
		t.Fatal(err)
	}
	if x.Display != ":97" {
		t.Errorf("display %q", x.Display)
	}
	x.Stop()
	if _, err := StartXvfb(ctx, path, 98, 0, 480); err == nil {
		t.Error("a screen with no width started")
	}
}
