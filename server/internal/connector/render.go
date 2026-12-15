package connector

import (
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Labels on everything Workbench makes for a connector.
const (
	LabelManagedBy = "workbench.dev/managed-by"
	LabelCrew      = "workbench.dev/crew"
	LabelConnector = "workbench.dev/connector"
	LabelPurpose   = "workbench.dev/purpose"
	managedBy      = "workbench-server"
)

// Where the server reads its two mounted files.
const (
	port             = 8080
	callerTokenDir   = "/var/run/connector/caller"
	upstreamTokenDir = "/var/run/connector/upstream"
	tokenKey         = "token"
	containerName    = "connector"
)

// Workload is one run of a connector: a test copy, or the real one in its
// crew's namespace.
type Workload struct {
	Namespace string
	// Name names the Deployment, Service and NetworkPolicy; the Secrets add
	// -caller and -upstream.
	Name     string
	CrewSlug string
	Spec     Spec
	ImageRef string
	// Writes serves the write tools. Always false for a test copy.
	Writes  bool
	Purpose string
	// Ingress picks who may connect: pods in that namespace with those
	// labels, or every pod of the workload's own namespace when Labels is
	// empty.
	IngressNamespace string
	IngressLabels    map[string]string
	// AlsoFrom are further pods that may connect, in another namespace: the
	// kagent controller that lists a crew connector's tools.
	AlsoFrom []Peer
}

// Peer is a set of pods in one namespace.
type Peer struct {
	Namespace string
	Labels    map[string]string
}

func (p Peer) peer() networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": p.Namespace}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: p.Labels}}
}

// CallerSecret is the Secret holding the token callers send.
func (w Workload) CallerSecret() string { return w.Name + "-caller" }

// HeaderSecret is the Secret holding the caller token as the whole
// Authorization header ("Bearer <token>"), for a RemoteMCPServer's
// headersFrom.
func (w Workload) HeaderSecret() string { return w.Name + "-caller-header" }

// UpstreamSecret is the Secret holding the other system's credential.
func (w Workload) UpstreamSecret() string { return w.Name + "-upstream" }

// Host is the Service's host and port inside the cluster.
func (w Workload) Host() string {
	return w.Name + "." + w.Namespace + ".svc.cluster.local:8080"
}

// URL is the address agents and Workbench call.
func (w Workload) URL() string { return "http://" + w.Host() + w.Spec.Path }

func (w Workload) labels() map[string]string {
	return map[string]string{LabelManagedBy: managedBy, LabelCrew: w.CrewSlug, LabelConnector: w.Spec.Name, LabelPurpose: w.Purpose,
		"app.kubernetes.io/name": w.Name}
}

func (w Workload) selector() map[string]string {
	return map[string]string{"app.kubernetes.io/name": w.Name, LabelPurpose: w.Purpose}
}

func (w Workload) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: w.Namespace, Labels: w.labels()}
}

// Deployment runs the connector's image with the least it needs: no
// service account token, no root, no writable root file system, the caller
// token and the credential as read-only files, and writes off unless
// approved.
func (w Workload) Deployment() *appsv1.Deployment {
	one := int32(1)
	no, yes := false, true
	uid := int64(10001)
	env := []corev1.EnvVar{
		{Name: "PORT", Value: "8080"},
		{Name: "UPSTREAM_BASE_URL", Value: w.Spec.Egress[0].Origin},
		{Name: "CONNECTOR_CALLER_TOKEN_FILE", Value: callerTokenDir + "/" + tokenKey},
		{Name: "MCP_ALLOWED_HOSTS", Value: w.Host()},
		{Name: "CONNECTOR_ALLOW_WRITES", Value: boolString(w.Writes)},
		{Name: "PYTHONDONTWRITEBYTECODE", Value: "1"},
	}
	volumes := []corev1.Volume{
		{Name: "caller", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: w.CallerSecret()}}},
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: ptr(resource.MustParse("64Mi"))}}},
	}
	mounts := []corev1.VolumeMount{{Name: "caller", MountPath: callerTokenDir, ReadOnly: true}, {Name: "tmp", MountPath: "/tmp"}}
	if c := w.Spec.Credential; c != nil {
		env = append(env,
			corev1.EnvVar{Name: "UPSTREAM_TOKEN_FILE", Value: upstreamTokenDir + "/" + tokenKey},
			corev1.EnvVar{Name: "UPSTREAM_AUTH_HEADER", Value: c.Header},
			corev1.EnvVar{Name: "UPSTREAM_AUTH_PREFIX", Value: c.Prefix})
		volumes = append(volumes, corev1.Volume{Name: "upstream", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: w.UpstreamSecret()}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "upstream", MountPath: upstreamTokenDir, ReadOnly: true})
	}
	return &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: w.meta(w.Name),
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: w.selector()},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: w.labels()},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: &no,
					EnableServiceLinks:           &no,
					SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &yes, RunAsUser: &uid, RunAsGroup: &uid, FSGroup: &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
					Containers: []corev1.Container{{
						Name:  containerName,
						Image: w.ImageRef,
						Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
						Env:   env,
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
							Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
							Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
						},
						ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(port)}},
							PeriodSeconds: 5},
						VolumeMounts: mounts,
					}},
					Volumes: volumes,
				},
			},
		},
	}
}

// Service is the connector's address inside the cluster.
func (w Workload) Service() *corev1.Service {
	return &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: w.meta(w.Name),
		Spec: corev1.ServiceSpec{Selector: w.selector(),
			Ports: []corev1.ServicePort{{Name: "http", Port: port, TargetPort: intstr.FromInt32(port)}}},
	}
}

// privateRanges are never reachable from a connector: other pods and
// services, the node, and the metadata server.
var privateRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"}

// NetworkPolicy lets in only the chosen callers, and lets the connector out
// only to DNS and to public addresses on 443. A NetworkPolicy cannot name a
// host, so the egress origins are held by the connector itself (it calls
// only UPSTREAM_BASE_URL) and by the cluster's EgressPolicy where one runs.
func (w Workload) NetworkPolicy() *networkingv1.NetworkPolicy {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	from := networkingv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{}}
	if len(w.IngressLabels) > 0 {
		from = Peer{Namespace: w.IngressNamespace, Labels: w.IngressLabels}.peer()
	}
	peers := []networkingv1.NetworkPolicyPeer{from}
	for _, p := range w.AlsoFrom {
		peers = append(peers, p.peer())
	}
	https, dns := intstr.FromInt32(443), intstr.FromInt32(53)
	in := intstr.FromInt32(port)
	return &networkingv1.NetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: w.meta(w.Name),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: w.selector()},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: peers, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &in}}}},
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{}}},
					Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dns}, {Protocol: &tcp, Port: &dns}}},
				{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: privateRanges}}},
					Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &https}}},
			},
		},
	}
}

// Secret is an Opaque Secret with one key, token.
func (w Workload) Secret(name string, value []byte) *corev1.Secret {
	return &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: w.meta(name),
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{tokenKey: value},
	}
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func ptr[T any](v T) *T { return &v }

// testCopyName is a test copy's object name in the shared drafts
// namespace: the crew's slug and the connector's name, cut to a DNS label
// with the connector's ID to keep it unique.
func testCopyName(crewSlug, name, id string) string {
	tail := strings.ToLower(id)
	if i := strings.IndexByte(tail, '_'); i >= 0 {
		tail = tail[i+1:]
	}
	if len(tail) > 8 {
		tail = tail[:8]
	}
	base := crewSlug + "-" + name
	// 63 for a DNS label, less "-" and the tail, less "-upstream" on the
	// longest Secret name.
	if max := 63 - 1 - len(tail) - len("-upstream"); len(base) > max {
		base = strings.TrimRight(base[:max], "-")
	}
	return base + "-" + tail
}
