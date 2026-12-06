package k8s

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/tibrezus/harmostes/api/v1alpha1"
)

// Pod observability helpers shared by every surface that renders attempt
// internals (the UI server and the ops core behind the CLI/MCP — issue
// #996). Single-sourced here so the surfaces cannot drift on which
// container streams, or on which exit code counts.

// ResolveContainer picks the worker container to stream: the attempt Job
// names it "run"; legacy pool pods named it "worker". Falls back to the
// first container so a future rename degrades to best-effort, not failure.
func ResolveContainer(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	for _, name := range []string{"run", "worker"} {
		for _, c := range pod.Spec.Containers {
			if c.Name == name {
				return name
			}
		}
	}
	if len(pod.Spec.Containers) > 0 {
		return pod.Spec.Containers[0].Name
	}
	return ""
}

// PodExitCode extracts the resolved container's exit code from the pod's
// statuses: the last termination wins over the current state (a restarted
// container's final exit is what matters). Nil while the container has not
// terminated.
func PodExitCode(pod *corev1.Pod) *int32 {
	want := ResolveContainer(pod)
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != want {
			continue
		}
		if cs.LastTerminationState.Terminated != nil {
			code := cs.LastTerminationState.Terminated.ExitCode
			return &code
		}
		if cs.State.Terminated != nil {
			code := cs.State.Terminated.ExitCode
			return &code
		}
	}
	return nil
}

// ListAttemptPods lists the pods of one attempt (the harmostes.dev/attempt
// label binds pods to their attempt — the same selector the UI uses).
func ListAttemptPods(ctx context.Context, c client.Client, namespace, attemptName string) ([]corev1.Pod, error) {
	var podList corev1.PodList
	if err := c.List(ctx, &podList,
		client.InNamespace(namespace),
		client.MatchingLabels{v1alpha1.AttemptLabel: attemptName},
	); err != nil {
		return nil, fmt.Errorf("list pods for attempt %s: %w", attemptName, err)
	}
	return podList.Items, nil
}

// AttemptPod finds the pod implementing a named run inside an attempt. A
// forged run name must never reach pod logs: the run must exist in the
// attempt's recorded run list AND a live pod must carry its name (the
// worker names its pod via the downward API). A run without a matching
// pod is a recycled pod, not a lookup failure.
func AttemptPod(ctx context.Context, c client.Client, namespace, attemptName, runName string) (*corev1.Pod, error) {
	pods, err := ListAttemptPods(ctx, c, namespace, attemptName)
	if err != nil {
		return nil, err
	}
	for i := range pods {
		if pods[i].Name == runName {
			return &pods[i], nil
		}
	}
	return nil, nil
}

// GetPod logs fetch (snapshot): the tail of one container's log stream.
// Injected as an interface so tests can stub the clientset subresource.
type PodLogClient interface {
	Logs(ctx context.Context, namespace, podName, container string, tailLines int64) (string, error)
}

// ClientsetPodLogs reads pod logs through the clientset's typed Pods
// subresource (the only API that serves them; the controller-runtime
// client cannot).
type ClientsetPodLogs struct {
	// GetLogs is clientset.CoreV1().Pods(ns).GetLogs(pod, opts).Do(ctx).String()
	GetLogs func(ctx context.Context, namespace, podName, container string, tailLines int64) (string, error)
}

func (l ClientsetPodLogs) Logs(ctx context.Context, namespace, podName, container string, tailLines int64) (string, error) {
	return l.GetLogs(ctx, namespace, podName, container, tailLines)
}
