package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentv1beta "github.com/lightrun-platform/lightrun-k8s-operator/api/v1beta"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func Test_findEnvVarIndex(t *testing.T) {
	type args struct {
		envVarName string
		envVarList []corev1.EnvVar
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "correctly finds the index of the env var",
			args: args{
				envVarName: "test",
				envVarList: []corev1.EnvVar{
					{
						Name:  "test",
						Value: "test",
					},
				},
			},
			want: 0,
		},
		{
			name: "env var not found",
			args: args{
				envVarName: "test",
				envVarList: []corev1.EnvVar{
					{
						Name:  "test1",
						Value: "test",
					},
				},
			},
			want: -1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := findEnvVarIndex(tt.args.envVarName, tt.args.envVarList); got != tt.want {
				t.Errorf("findEnvVarIndex() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_agentEnvVarArgument(t *testing.T) {
	type args struct {
		mountPath     string
		agentCliFlags string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "correctly returns the agent env var argument",
			args: args{
				mountPath:     "test",
				agentCliFlags: "test",
			},
			want:    "-agentpath:test/agent/lightrun_agent.so=test",
			wantErr: false,
		},
		{
			name: "correctly returns the agent env var argument",
			args: args{
				mountPath:     "test",
				agentCliFlags: "",
			},
			want:    "-agentpath:test/agent/lightrun_agent.so",
			wantErr: false,
		},
		{
			name: "return error when agentpath with agentCliFlags has more than 1024 chars",
			args: args{
				mountPath:     "test",
				agentCliFlags: strings.Repeat("a", 1024),
			},
			want:    "",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := agentEnvVarArgument(tt.args.mountPath, tt.args.agentCliFlags)
			if (err != nil) != tt.wantErr {
				t.Errorf("agentEnvVarArgument() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("agentEnvVarArgument() = %v, want %v", got, tt.want)
			}
		})
	}
}

type stubStatusClient struct {
	client.Client
}

func (s *stubStatusClient) Status() client.SubResourceWriter {
	return &stubStatusWriter{}
}

type stubStatusWriter struct {
	client.SubResourceWriter
}

func (w *stubStatusWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	return nil
}

func Test_statusConditionTransitions(t *testing.T) {
	instance := &agentv1beta.LightrunJavaAgent{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "agent-a",
			Namespace:  "default",
			Generation: 1,
		},
	}

	reconciler := &LightrunJavaAgentReconciler{
		Client: &stubStatusClient{},
	}

	ctx := context.Background()

	// Transition 1: initial failure sets ReconcileFailed=True.
	_, err := reconciler.errorStatus(ctx, instance, errors.New("deployment already patched: demo"))
	if err == nil {
		t.Fatalf("expected error from errorStatus")
	}
	if cond := meta.FindStatusCondition(instance.Status.Conditions, reconcileTypeNotProgressing); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("expected ReconcileFailed=True, got %+v", cond)
	}
	if instance.Status.WorkloadStatus != reconcileTypeNotProgressing {
		t.Fatalf("expected WorkloadStatus=%q, got %q", reconcileTypeNotProgressing, instance.Status.WorkloadStatus)
	}

	// Transition 2: subsequent success sets Ready=True and clears ReconcileFailed to False.
	_, err = reconciler.successStatus(ctx, instance, reconcileTypeReady)
	if err != nil {
		t.Fatalf("unexpected error from successStatus: %v", err)
	}
	if cond := meta.FindStatusCondition(instance.Status.Conditions, reconcileTypeReady); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("expected Ready=True, got %+v", cond)
	}
	if cond := meta.FindStatusCondition(instance.Status.Conditions, reconcileTypeNotProgressing); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Fatalf("expected stale ReconcileFailed to transition to False, got %+v", cond)
	}
	if instance.Status.WorkloadStatus != reconcileTypeReady {
		t.Fatalf("expected WorkloadStatus=%q, got %q", reconcileTypeReady, instance.Status.WorkloadStatus)
	}

	// Transition 3: later failure sets ReconcileFailed=True and clears Ready to False.
	_, err = reconciler.errorStatus(ctx, instance, errors.New("deployment not found: demo"))
	if err == nil {
		t.Fatalf("expected error from errorStatus")
	}
	if cond := meta.FindStatusCondition(instance.Status.Conditions, reconcileTypeNotProgressing); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("expected ReconcileFailed=True, got %+v", cond)
	}
	if cond := meta.FindStatusCondition(instance.Status.Conditions, reconcileTypeReady); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Fatalf("expected stale Ready to transition to False, got %+v", cond)
	}
	if instance.Status.WorkloadStatus != reconcileTypeNotProgressing {
		t.Fatalf("expected WorkloadStatus=%q, got %q", reconcileTypeNotProgressing, instance.Status.WorkloadStatus)
	}
}
