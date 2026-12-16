//go:build e2e

// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	andv1 "github.com/ovn-kubernetes/plexus/api/administrativenetworkdomain/v1beta1"
	"github.com/ovn-kubernetes/plexus/internal/testscheme"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	probeImage  = "nicolaka/netshoot"
	probeLabel  = "plexus-e2e"
	probePrefix = "plexus-e2e"
)

type cluster struct {
	name        string
	config      *rest.Config
	client      ctrlclient.Client
	core        kubernetes.Interface
	createdPods []podRef
}

type podRef struct {
	namespace string
	name      string
	uid       types.UID
	ip        string
}

func newCluster(name, path string) (*cluster, error) {
	config, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, err
	}
	s := runtime.NewScheme()
	if err := testscheme.AddAll(s); err != nil {
		return nil, err
	}
	cl, err := ctrlclient.New(config, ctrlclient.Options{Scheme: s})
	if err != nil {
		return nil, err
	}
	core, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return &cluster{name: name, config: config, client: cl, core: core}, nil
}

func (c *cluster) get(ctx context.Context, name string, object ctrlclient.Object) error {
	return c.client.Get(ctx, types.NamespacedName{Name: name}, object)
}

func (c *cluster) getPod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return c.core.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

func (c *cluster) createPod(ctx context.Context, namespace string) (podRef, error) {
	pod, err := c.core.CoreV1().Pods(namespace).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: probePrefix + "-", Namespace: namespace, Labels: map[string]string{probeLabel: "true"}},
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{
			Name: "probe", Image: probeImage, Command: []string{"sleep", "3600"},
		}}},
	}, metav1.CreateOptions{})
	if err != nil {
		return podRef{}, err
	}
	ref := podRef{namespace: namespace, name: pod.Name, uid: pod.UID}
	c.createdPods = append(c.createdPods, ref)
	return ref, nil
}

func (c *cluster) waitPodIP(ctx context.Context, namespace, name string) (string, error) {
	deadline, cancel := context.WithTimeout(ctx, *e2eTimeout)
	defer cancel()
	var phase corev1.PodPhase
	var lastErr error
	for {
		pod, err := c.getPod(deadline, namespace, name)
		if err == nil {
			phase = pod.Status.Phase
			if podReady(pod) {
				ip, parseErr := primaryUDNIP(pod.Annotations["k8s.ovn.org/pod-networks"])
				if parseErr == nil {
					return ip, nil
				}
				err = parseErr
			}
		}
		if err != nil {
			lastErr = err
		}
		if deadline.Err() != nil {
			warning := c.lastPodWarning(ctx, namespace, name)
			return "", fmt.Errorf("%s/%s on %s did not become ready with a primary UDN IP (phase %s, latest warning %q): %w",
				namespace, name, c.name, phase, warning, errors.Join(deadline.Err(), lastErr))
		}
		select {
		case <-time.After(time.Second):
		case <-deadline.Done():
		}
	}
}

func (c *cluster) lastPodWarning(ctx context.Context, namespace, name string) string {
	request, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	events, err := c.core.CoreV1().Events(namespace).List(request, metav1.ListOptions{
		FieldSelector: "involvedObject.name=" + name,
	})
	if err != nil {
		return "events unavailable: " + err.Error()
	}
	var latest *corev1.Event
	for i := range events.Items {
		event := &events.Items[i]
		if event.Type == corev1.EventTypeWarning && (latest == nil || event.LastTimestamp.After(latest.LastTimestamp.Time)) {
			latest = event
		}
	}
	if latest == nil {
		return "none"
	}
	return latest.Reason + ": " + latest.Message
}

func podReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func primaryUDNIP(annotation string) (string, error) {
	var networks map[string]struct {
		Role        string   `json:"role"`
		IPAddresses []string `json:"ip_addresses"`
		IPAddress   string   `json:"ip_address"`
	}
	if err := json.Unmarshal([]byte(annotation), &networks); err != nil {
		return "", fmt.Errorf("parsing pod-networks annotation: %w", err)
	}
	for _, info := range networks {
		if info.Role != "primary" {
			continue
		}
		if len(info.IPAddresses) > 0 {
			return strings.Split(info.IPAddresses[0], "/")[0], nil
		}
		if info.IPAddress != "" {
			return strings.Split(info.IPAddress, "/")[0], nil
		}
	}
	return "", errors.New("no primary UDN IP in pod-networks annotation")
}

type probeExecError struct {
	err    error
	stdout string
	stderr string
}

func (e *probeExecError) Error() string { return fmt.Sprintf("%v: %s %s", e.err, e.stdout, e.stderr) }
func (e *probeExecError) Unwrap() error { return e.err }

func (c *cluster) exec(ctx context.Context, namespace, pod string, command ...string) error {
	req := c.core.CoreV1().RESTClient().Post().Resource("pods").Name(pod).Namespace(namespace).SubResource("exec")
	req.VersionedParams(&corev1.PodExecOptions{Container: "probe", Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(c.config, "POST", req.URL())
	if err != nil {
		return err
	}
	var stdout, stderr bytes.Buffer
	if err := executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr}); err != nil {
		return fmt.Errorf("exec %v on %s/%s: %w", command, namespace, pod,
			&probeExecError{err: err, stdout: stdout.String(), stderr: stderr.String()})
	}
	return nil
}

func (c *cluster) ping(ctx context.Context, namespace, pod, ip string, count, seconds int) error {
	return c.exec(ctx, namespace, pod, "ping", fmt.Sprintf("-c%d", count), fmt.Sprintf("-W%d", seconds), ip)
}

// isPingUnreachable accepts a completed ping with packet loss, not an exec or
// transport failure that happened before reachability could be tested.
func isPingUnreachable(err error) bool {
	var exitErr utilexec.ExitError
	var execErr *probeExecError
	return errors.As(err, &exitErr) && exitErr.ExitStatus() == 1 &&
		errors.As(err, &execErr) && strings.Contains(execErr.stdout, "0 received")
}

func (c *cluster) cleanupPods(ctx context.Context) error {
	var failures []error
	for _, pod := range c.createdPods {
		uid := pod.uid
		zero := int64(0)
		err := c.core.CoreV1().Pods(pod.namespace).Delete(ctx, pod.name, metav1.DeleteOptions{
			Preconditions:      &metav1.Preconditions{UID: &uid},
			GracePeriodSeconds: &zero,
		})
		if err != nil && !apierrors.IsNotFound(err) {
			failures = append(failures, fmt.Errorf("deleting %s/%s: %w", pod.namespace, pod.name, err))
			continue
		}
		err = wait.PollUntilContextTimeout(ctx, time.Second, *e2eTimeout, true, func(ctx context.Context) (bool, error) {
			_, err := c.getPod(ctx, pod.namespace, pod.name)
			return apierrors.IsNotFound(err), nil
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("waiting for %s/%s deletion: %w", pod.namespace, pod.name, err))
		}
	}
	return errors.Join(failures...)
}

func conditionTrue(conditions []metav1.Condition, name string) bool {
	for _, condition := range conditions {
		if condition.Type == name {
			return condition.Status == metav1.ConditionTrue
		}
	}
	return false
}

func (c *cluster) controllerLogs(ctx context.Context, pod string) (string, error) {
	stream, err := c.core.CoreV1().Pods("plexus-system").GetLogs(pod, &corev1.PodLogOptions{TailLines: int64Ptr(50)}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	data, err := io.ReadAll(stream)
	return string(data), err
}

func int64Ptr(n int64) *int64 { return &n }

func defaultAND() *andv1.AdministrativeNetworkDomain {
	return &andv1.AdministrativeNetworkDomain{
		ObjectMeta: metav1.ObjectMeta{Name: *andName},
		Spec: andv1.AdministrativeNetworkDomainSpec{Subnets: []andv1.Subnet{
			{Name: "web", CIDRs: []andv1.CIDR{"10.0.1.0/24"}, Type: andv1.SubnetTypePublic},
			{Name: "app", CIDRs: []andv1.CIDR{"10.0.10.0/24"}, Type: andv1.SubnetTypePrivate},
			{Name: "db", CIDRs: []andv1.CIDR{"10.0.20.0/24"}, Type: andv1.SubnetTypeIsolated},
		}},
	}
}
