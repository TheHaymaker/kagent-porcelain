package integration

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestKubeBrowsersLaunch(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	asked := ""
	k := KubeBrowsers{Client: c, Namespace: "workbench-setup", Image: "setup-browser@sha256:abc",
		EgressProxy: "setup-egress.workbench-setup.svc:3128",
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			asked = host
			return []netip.Addr{netip.MustParseAddr("10.4.0.9")}, nil
		}}
	name, err := k.Launch(context.Background(), BrowserLaunch{RunID: "Run_1", Key: "k", StartURL: "https://gitlab.com/", Hosts: []string{"gitlab.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if asked != "setup-egress.workbench-setup.svc" {
		t.Errorf("looked up %q", asked)
	}
	pod := &corev1.Pod{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "workbench-setup", Name: name}, pod); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["SETUP_BROWSER_PROXY"] != "10.4.0.9:3128" {
		t.Errorf("proxy %q, want the looked-up address", env["SETUP_BROWSER_PROXY"])
	}
	lim := pod.Spec.Containers[0].Resources.Limits
	for r, want := range map[corev1.ResourceName]string{corev1.ResourceCPU: "1", corev1.ResourceMemory: "2Gi", corev1.ResourceEphemeralStorage: "256Mi"} {
		if q, ok := lim[r]; !ok || q.Cmp(resource.MustParse(want)) != 0 {
			t.Errorf("limit %s = %v, want %s", r, lim[r], want)
		}
	}
	if *pod.Spec.AutomountServiceAccountToken || *pod.Spec.EnableServiceLinks {
		t.Error("the pod has a token or service links")
	}
	if _, ok := env["SETUP_BROWSER_XVFB"]; ok {
		t.Error("the browser runs headless by default; it should use the image's virtual screen")
	}

	// The headless test: the pod clears the image's Xvfb path.
	k.Headless = true
	name, err = k.Launch(context.Background(), BrowserLaunch{RunID: "run-headless", Key: "k", StartURL: "https://gitlab.com/", Hosts: []string{"gitlab.com"}})
	if err != nil {
		t.Fatal(err)
	}
	pod = &corev1.Pod{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "workbench-setup", Name: name}, pod); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "SETUP_BROWSER_XVFB" {
			found = e.Value == ""
		}
	}
	if !found {
		t.Error("a headless launch should set SETUP_BROWSER_XVFB to empty")
	}
	k.Headless = false

	// No proxy address, no browser: it would have no way out but the one
	// the policy is meant to close.
	k.Resolve = func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") }
	if _, err := k.Launch(context.Background(), BrowserLaunch{RunID: "run-2", Key: "k", StartURL: "https://gitlab.com/", Hosts: []string{"gitlab.com"}}); err == nil {
		t.Error("launched without the egress proxy's address")
	}
	k.EgressProxy = "10.4.0.10:3128"
	k.Resolve = nil
	if a, err := k.proxyAddr(context.Background()); err != nil || a != "10.4.0.10:3128" {
		t.Errorf("an address proxy: %q %v", a, err)
	}
}
