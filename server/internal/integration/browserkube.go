package integration

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// BrowserLaunch is one run's setup browser.
type BrowserLaunch struct {
	RunID string
	// Key is the relay key the server calls the browser with.
	Key string
	// StartURL is the first page; Hosts are the only hosts it may load.
	StartURL string
	Hosts    []string
}

// BrowserPods starts and removes setup browsers. KubeBrowsers implements
// it; tests use their own.
type BrowserPods interface {
	// Launch starts a run's browser and returns its pod's name.
	Launch(ctx context.Context, l BrowserLaunch) (string, error)
	// Address is the browser's base URL once its pod runs, and if not, why
	// in a few words.
	Address(ctx context.Context, pod string) (addr string, ready bool, why string, err error)
	// Remove deletes a browser; one already gone is not an error.
	Remove(ctx context.Context, pod string) error
	// List names every setup browser pod there is.
	List(ctx context.Context) ([]BrowserPod, error)
}

// BrowserPod is a setup browser pod that exists.
type BrowserPod struct {
	Name    string
	Created time.Time
}

// Labels of setup browser pods.
const (
	browserAppLabel = "app.kubernetes.io/name"
	browserApp      = "setup-browser"
	browserRunLabel = "workbench.dev/setup-run"
	browserPort     = 8080
	// browserKeyPath is where the pod reads its relay key.
	browserKeyDir = "/var/run/setup-browser"
)

// KubeBrowsers runs each setup browser as a bare pod in its own namespace.
// The pod has no service account token, runs as a non-root user with every
// capability dropped, and holds only its relay key; the namespace's network
// rules (deploy) let only Workbench's server reach it and let it reach only
// the setup egress proxy, which opens tunnels only to the run's hosts.
type KubeBrowsers struct {
	Client    client.Client
	Namespace string
	Image     string
	// EgressProxy is the setup egress proxy as host:port. Its name is
	// looked up here, so the browser is handed an address and needs no DNS.
	EgressProxy string
	// Headless starts each browser without its virtual screen (the image
	// runs Chrome on Xvfb by default). Only for a test of bot checks.
	Headless bool
	// Resolve looks a name up; nil means the system resolver (tests).
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// proxyAddr is the egress proxy as address:port.
func (k KubeBrowsers) proxyAddr(ctx context.Context) (string, error) {
	host, port, err := net.SplitHostPort(k.EgressProxy)
	if err != nil || host == "" {
		return "", fmt.Errorf("the setup egress proxy %q is not host:port", k.EgressProxy)
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return net.JoinHostPort(a.String(), port), nil
	}
	resolve := k.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := resolve(rctx, host)
	if err != nil || len(addrs) == 0 {
		return "", fmt.Errorf("looking up the setup egress proxy %s (is the chart's setup-egress Service there?): %w", host, errors.Join(err, errors.New("no address")))
	}
	return net.JoinHostPort(addrs[0].Unmap().String(), port), nil
}

var podNameUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// BrowserPodName is the pod name for a run: setup-browser-<run>.
func BrowserPodName(runID string) string {
	n := "setup-browser-" + strings.Trim(podNameUnsafe.ReplaceAllString(strings.ToLower(runID), "-"), "-")
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// Launch implements BrowserPods.
func (k KubeBrowsers) Launch(ctx context.Context, l BrowserLaunch) (string, error) {
	name := BrowserPodName(l.RunID)
	proxy, err := k.proxyAddr(ctx)
	if err != nil {
		return "", err
	}
	labels := map[string]string{browserAppLabel: browserApp, browserRunLabel: strings.TrimPrefix(name, "setup-browser-"),
		"app.kubernetes.io/part-of": "workbench"}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k.Namespace, Labels: labels},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: ref(false),
			EnableServiceLinks:           ref(false),
			// The browser exits on its own after an hour at most; this is
			// the backstop.
			ActiveDeadlineSeconds: ref(int64(75 * 60)),
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: ref(true), RunAsUser: ref(int64(65532)),
				RunAsGroup: ref(int64(65532)), FSGroup: ref(int64(65532)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Containers: []corev1.Container{{
				Name:  "browser",
				Image: k.Image,
				Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: browserPort}},
				Env: []corev1.EnvVar{
					{Name: "LISTEN_ADDR", Value: fmt.Sprintf(":%d", browserPort)},
					{Name: "SETUP_BROWSER_START_URL", Value: l.StartURL},
					{Name: "SETUP_BROWSER_HOSTS", Value: strings.Join(l.Hosts, ",")},
					// Every request goes through the egress proxy, and the
					// browser will not start if it can reach anything else.
					{Name: "SETUP_BROWSER_PROXY", Value: proxy},
					{Name: "SETUP_BROWSER_RELAY_KEY_FILE", Value: browserKeyDir + "/relay-key"},
					// Chromium's own sandbox needs user namespaces this pod
					// does not get; seccomp, the non-root user and dropped
					// capabilities apply.
					{Name: "BROWSER_NO_SANDBOX", Value: "true"},
				},
				// SETUP_BROWSER_XVFB is set below only for a headless test.
				ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz",
					Port: intstr.FromString("http")}}, PeriodSeconds: 2},
				// /tmp is memory: its 512Mi counts against the memory limit,
				// which leaves Chromium 1.5GiB. Nothing else is written.
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("768Mi"),
						corev1.ResourceEphemeralStorage: resource.MustParse("64Mi")},
					Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("2Gi"),
						corev1.ResourceEphemeralStorage: resource.MustParse("256Mi")},
				},
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ref(false), ReadOnlyRootFilesystem: ref(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
				VolumeMounts: []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}, {Name: "key", MountPath: browserKeyDir, ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{
				{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory,
					SizeLimit: ref(resource.MustParse("512Mi"))}}},
				{Name: "key", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
					DefaultMode: ref(int32(0o440))}}},
			},
		},
	}
	if k.Headless {
		// An empty Xvfb path overrides the image's: Chrome runs headless.
		c := &pod.Spec.Containers[0]
		c.Env = append(c.Env, corev1.EnvVar{Name: "SETUP_BROWSER_XVFB", Value: ""})
	}
	if err := k.Client.Create(ctx, pod); err != nil {
		return "", fmt.Errorf("starting the setup browser: %w", err)
	}
	// The Secret belongs to the pod, so it goes when the pod goes. The
	// kubelet waits for it before starting the container.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k.Namespace, Labels: labels,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: name, UID: pod.UID}}},
		Type:      corev1.SecretTypeOpaque,
		Immutable: ref(true),
		Data:      map[string][]byte{"relay-key": []byte(l.Key)},
	}
	if err := k.Client.Create(ctx, secret); err != nil {
		_ = k.Remove(context.WithoutCancel(ctx), name)
		return "", fmt.Errorf("storing the setup browser's key: %w", err)
	}
	return name, nil
}

// Address implements BrowserPods.
func (k KubeBrowsers) Address(ctx context.Context, name string) (string, bool, string, error) {
	pod := &corev1.Pod{}
	if err := k.Client.Get(ctx, client.ObjectKey{Namespace: k.Namespace, Name: name}, pod); err != nil {
		if apierrors.IsNotFound(err) {
			return "", false, "the browser's pod is gone", ErrBrowserGone
		}
		return "", false, "", err
	}
	switch pod.Status.Phase {
	case corev1.PodSucceeded, corev1.PodFailed:
		return "", false, "the browser stopped", ErrBrowserGone
	}
	why := "starting"
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" {
			why = w.Reason
		}
		if cs.Ready && pod.Status.PodIP != "" {
			return fmt.Sprintf("http://%s:%d", pod.Status.PodIP, browserPort), true, "", nil
		}
	}
	return "", false, why, nil
}

// Remove implements BrowserPods.
func (k KubeBrowsers) Remove(ctx context.Context, name string) error {
	err := k.Client.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k.Namespace}},
		client.GracePeriodSeconds(5))
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	// The Secret goes with its pod; delete it too in case the pod never got
	// as far as owning it.
	err = k.Client.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k.Namespace}})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// List implements BrowserPods.
func (k KubeBrowsers) List(ctx context.Context) ([]BrowserPod, error) {
	var pods corev1.PodList
	if err := k.Client.List(ctx, &pods, client.InNamespace(k.Namespace), client.MatchingLabels{browserAppLabel: browserApp}); err != nil {
		return nil, err
	}
	out := make([]BrowserPod, 0, len(pods.Items))
	for _, p := range pods.Items {
		out = append(out, BrowserPod{Name: p.Name, Created: p.CreationTimestamp.Time})
	}
	return out, nil
}

func ref[T any](v T) *T { return &v }
