package connector

import (
	"context"
	"fmt"
	"strings"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Cluster is what the service needs of Kubernetes. Kube implements it; tests
// use MemoryCluster.
type Cluster interface {
	// Apply creates or replaces each object.
	Apply(ctx context.Context, objs ...client.Object) error
	// SecretValue reads one key of a Secret; empty, with no error, when the
	// Secret is not there.
	SecretValue(ctx context.Context, namespace, name, key string) ([]byte, error)
	// Ready says whether a Deployment's pods are up, and if not, why in a few
	// words when Kubernetes says.
	Ready(ctx context.Context, namespace, name string) (bool, string, error)
	// RunningImage is the image, by digest, that a ready Deployment's pods
	// run: "" when no pod reports one yet, or its pods run different ones.
	RunningImage(ctx context.Context, namespace, name string) (string, error)
}

// Kube implements Cluster with a controller-runtime client.
type Kube struct {
	Client client.Client
}

// Apply implements Cluster.
func (k Kube) Apply(ctx context.Context, objs ...client.Object) error {
	for _, o := range objs {
		have, ok := o.DeepCopyObject().(client.Object)
		if !ok {
			return fmt.Errorf("apply %T: not an object", o)
		}
		err := k.Client.Get(ctx, client.ObjectKeyFromObject(o), have)
		if apierrors.IsNotFound(err) {
			if err := k.Client.Create(ctx, o); err != nil {
				return fmt.Errorf("create %s %s: %w", o.GetObjectKind().GroupVersionKind().Kind, o.GetName(), err)
			}
			continue
		}
		if err != nil {
			return err
		}
		o.SetResourceVersion(have.GetResourceVersion())
		if svc, ok := o.(*corev1.Service); ok {
			// A Service keeps the address it was given.
			old := have.(*corev1.Service)
			svc.Spec.ClusterIP, svc.Spec.ClusterIPs = old.Spec.ClusterIP, old.Spec.ClusterIPs
		}
		if err := k.Client.Update(ctx, o); err != nil {
			return fmt.Errorf("update %s %s: %w", o.GetObjectKind().GroupVersionKind().Kind, o.GetName(), err)
		}
	}
	return nil
}

// SecretValue implements Cluster.
func (k Kube) SecretValue(ctx context.Context, namespace, name, key string) ([]byte, error) {
	s := &corev1.Secret{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, s)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.Data[key], nil
}

// Ready implements Cluster.
func (k Kube) Ready(ctx context.Context, namespace, name string) (bool, string, error) {
	d := &appsv1.Deployment{}
	if err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, d); err != nil {
		return false, "", err
	}
	if d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas >= 1 && d.Status.AvailableReplicas >= 1 &&
		d.Status.UnavailableReplicas == 0 {
		return true, "", nil
	}
	why := "starting"
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse {
			why = c.Message
		}
	}
	// A pod that cannot pull its image or keeps crashing says so on itself.
	var pods corev1.PodList
	if err := k.Client.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err == nil {
		for _, p := range pods.Items {
			for _, cs := range p.Status.ContainerStatuses {
				if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" {
					why = w.Reason
				}
			}
		}
	}
	return false, why, nil
}

// RunningImage implements Cluster.
func (k Kube) RunningImage(ctx context.Context, namespace, name string) (string, error) {
	d := &appsv1.Deployment{}
	if err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, d); err != nil {
		return "", err
	}
	var pods corev1.PodList
	if err := k.Client.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil {
		return "", err
	}
	image := ""
	for _, p := range pods.Items {
		if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != containerName || !cs.Ready {
				continue
			}
			id := cs.ImageID
			if _, after, ok := strings.Cut(id, "://"); ok {
				id = after
			}
			if image != "" && image != id {
				// A rollout is under way: no one image answers yet.
				return "", nil
			}
			image = id
		}
	}
	return image, nil
}

// MemoryCluster records applied objects, for tests and development. Ready
// is true unless NotReady names the Deployment.
type MemoryCluster struct {
	mu       sync.Mutex
	Objects  map[string]client.Object // kind/namespace/name
	NotReady map[string]string
	// Images overrides the digest a Deployment's image reports running;
	// otherwise a pinned image runs as itself and a tagged one as Digest.
	Images map[string]string
	Fail   error
}

// Digest is what a tagged image runs as in MemoryCluster.
const Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func memKey(kind, namespace, name string) string { return kind + "/" + namespace + "/" + name }

// Apply implements Cluster.
func (m *MemoryCluster) Apply(_ context.Context, objs ...client.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if m.Objects == nil {
		m.Objects = map[string]client.Object{}
	}
	for _, o := range objs {
		m.Objects[memKey(o.GetObjectKind().GroupVersionKind().Kind, o.GetNamespace(), o.GetName())] = o.DeepCopyObject().(client.Object)
	}
	return nil
}

// Get returns an applied object.
func (m *MemoryCluster) Get(kind, namespace, name string) client.Object {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Objects[memKey(kind, namespace, name)]
}

// SecretValue implements Cluster.
func (m *MemoryCluster) SecretValue(_ context.Context, namespace, name, key string) ([]byte, error) {
	if s, ok := m.Get("Secret", namespace, name).(*corev1.Secret); ok {
		return s.Data[key], nil
	}
	return nil, nil
}

// Ready implements Cluster.
func (m *MemoryCluster) Ready(_ context.Context, namespace, name string) (bool, string, error) {
	if m.Get("Deployment", namespace, name) == nil {
		return false, "", apierrors.NewNotFound(appsv1.Resource("deployments"), name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if why, ok := m.NotReady[name]; ok {
		return false, why, nil
	}
	return true, "", nil
}

// RunningImage implements Cluster.
func (m *MemoryCluster) RunningImage(_ context.Context, namespace, name string) (string, error) {
	d, ok := m.Get("Deployment", namespace, name).(*appsv1.Deployment)
	if !ok {
		return "", apierrors.NewNotFound(appsv1.Resource("deployments"), name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if img, ok := m.Images[name]; ok {
		return img, nil
	}
	img := d.Spec.Template.Spec.Containers[0].Image
	if repo, pinned, ok := splitImage(img); ok && !pinned {
		return repo + "@" + Digest, nil
	}
	return img, nil
}
