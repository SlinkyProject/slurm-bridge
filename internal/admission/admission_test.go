// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	sched "sigs.k8s.io/scheduler-plugins/apis/scheduling/v1alpha1"

	"github.com/SlinkyProject/slurm-bridge/internal/dra"
	"github.com/SlinkyProject/slurm-bridge/internal/nodeinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/testutils"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

const (
	SchedulerName = "slurm-bridge-scheduler"
	namespace     = "slinky"
)

var _ = Describe("Pod Controller", func() {
	Context("SetupWithManager()", func() {
		It("Should initialize successfully", func() {
			mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme.Scheme})
			Expect(err).ToNot(HaveOccurred())

			r := &PodAdmission{}
			err = r.SetupWebhookWithManager(mgr)
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

func TestPodAdmission_Default(t *testing.T) {
	type args struct {
		ctx context.Context
		pod *corev1.Pod
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "Pod",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{}
			if err := r.Default(tt.args.ctx, tt.args.pod); (err != nil) != tt.wantErr {
				t.Errorf("PodAdmission.Default() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestPodRequestsNativeCPU(t *testing.T) {
	cpuDRA := corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + nodeinfo.DraDriverCpu)
	tests := []struct {
		name string
		pod  *corev1.Pod
		want bool
	}{
		{
			name: "native CPU only",
			pod: &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1"),
				}},
			}}}},
			want: true,
		},
		{
			name: "CPU DRA only",
			pod: &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					cpuDRA: resource.MustParse("1"),
				}},
			}}}},
		},
		{
			name: "native and DRA CPU in one container",
			pod: &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1"),
					cpuDRA:             resource.MustParse("1"),
				}},
			}}}},
			want: true,
		},
		{
			name: "native CPU in init container and DRA CPU in app container",
			pod: &corev1.Pod{Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("1"),
					}},
				}},
				Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
						cpuDRA: resource.MustParse("1"),
					}},
				}},
			}},
			want: true,
		},
		{
			name: "native pod-level CPU and container DRA CPU",
			pod: &corev1.Pod{Spec: corev1.PodSpec{
				Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1"),
				}},
				Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						cpuDRA: resource.MustParse("1"),
					}},
				}},
			}},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := podRequestsNativeCPU(tt.pod); got != tt.want {
				t.Fatalf("podRequestsNativeCPU() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateAnnotationConflicts(t *testing.T) {
	cpuDRA := corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + nodeinfo.DraDriverCpu)
	gpuDRA := corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + "gpu.nvidia.com")

	tests := []struct {
		name            string
		pod             *corev1.Pod
		wantErrContains string
	}{
		{
			name: "no annotations no DRA",
			pod:  &corev1.Pod{},
		},
		{
			name: "cpu-per-task without CPU DRA is allowed",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationCpuPerTask: "4",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("4"),
					}},
				}}},
			},
		},
		{
			name: "gres without GPU DRA is allowed",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationGres: "gpu:4",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						"nvidia.com/gpu": resource.MustParse("4"),
					}},
				}}},
			},
		},
		{
			name: "cpu-per-task with CPU DRA in container requests is rejected",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationCpuPerTask: "1",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						cpuDRA: resource.MustParse("4"),
					}},
				}}},
			},
			wantErrContains: wellknown.AnnotationCpuPerTask,
		},
		{
			name: "cpu-per-task with CPU DRA in init container limits is rejected",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationCpuPerTask: "1",
				}},
				Spec: corev1.PodSpec{InitContainers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
						cpuDRA: resource.MustParse("4"),
					}},
				}}},
			},
			wantErrContains: wellknown.AnnotationCpuPerTask,
		},
		{
			name: "gres with GPU DRA in container requests is rejected",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationGres: "gpu:nvidia:4",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						gpuDRA: resource.MustParse("4"),
					}},
				}}},
			},
			wantErrContains: wellknown.AnnotationGres,
		},
		{
			name: "cpu-per-task with GPU DRA (not CPU DRA) is allowed",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationCpuPerTask: "1",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						gpuDRA: resource.MustParse("4"),
					}},
				}}},
			},
		},
		{
			name: "gres with CPU DRA (not GPU DRA) is allowed",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					wellknown.AnnotationGres: "gpu:4",
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
						cpuDRA: resource.MustParse("4"),
					}},
				}}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := dra.DefaultRegistry()
			cpu, _ := registry.LookupByName("cpu")
			gpu, _ := registry.LookupByName("gpu.nvidia.com")
			classes := []client.Object{
				&resourcev1.DeviceClass{ObjectMeta: metav1.ObjectMeta{Name: nodeinfo.DraDriverCpu}, Spec: resourcev1.DeviceClassSpec{Selectors: []resourcev1.DeviceSelector{{CEL: &resourcev1.CELDeviceSelector{Expression: cpu.Selector}}}}},
				&resourcev1.DeviceClass{ObjectMeta: metav1.ObjectMeta{Name: "gpu.nvidia.com"}, Spec: resourcev1.DeviceClassSpec{Selectors: []resourcev1.DeviceSelector{{CEL: &resourcev1.CELDeviceSelector{Expression: gpu.Selector}}}}},
			}
			requests, err := registry.ResolvePod(t.Context(), fake.NewClientBuilder().WithObjects(classes...).Build(), tt.pod)
			if err != nil {
				t.Fatal(err)
			}
			err = validateAnnotationConflicts(tt.pod, requests)
			if tt.wantErrContains == "" {
				if err != nil {
					t.Fatalf("validateAnnotationConflicts() unexpected error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErrContains) {
				t.Fatalf("validateAnnotationConflicts() error = %v, want error containing %q", err, tt.wantErrContains)
			}
		})
	}
}

var _ = Describe("Admission Controller", func() {
	Context("SetupWithManager()", func() {
		It("Should have correct maps between expected schedulers", func() {
			mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme.Scheme})
			Expect(err).ToNot(HaveOccurred())

			r := &PodAdmission{}
			err = r.SetupWebhookWithManager(mgr)
			Expect(err).ToNot(HaveOccurred())

			// Test that the webhook is correctly registered
			Expect(mgr.GetWebhookServer()).NotTo(BeNil())
		})
	})
})

func TestPodAdmission_Namespaces(t *testing.T) {

	type args struct {
		ctx context.Context
		pod *corev1.Pod
	}
	tests := []struct {
		name         string
		args         args
		wantErr      bool
		sched        string
		wantNodeName string
	}{
		{
			name: "PodWithDefaultNamespace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: "default",
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: "test-scheduler",
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   "test-scheduler",
		},
		{
			name: "PodWithDefaultSchedulerAndInNamepsace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: namespace,
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: corev1.DefaultSchedulerName,
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   SchedulerName,
		},
		{
			name: "PodWithCustomSchedulerAndInNamepsace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: namespace,
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: "custom-scheduler",
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   "custom-scheduler",
		},
		{
			name: "PodInNamespace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: namespace,
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: corev1.DefaultSchedulerName,
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   SchedulerName,
		},
		{
			name: "PodWithSchedulerNameInUnmanagedNamespace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: SchedulerName,
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   SchedulerName,
		},
		{
			name: "PodWithDefaultSchedulerInUnmanagedNamespace",
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							"app": "test-app",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: corev1.DefaultSchedulerName,
						Containers: []corev1.Container{
							{
								Name:  "test-container",
								Image: "test-image",
							},
						},
					},
				},
			},
			wantErr: false,
			sched:   corev1.DefaultSchedulerName,
		},
		{
			name: "PodWithNodeNameOnCreateInManagedNamespace_clearsNodeName",
			args: args{
				ctx: contextWithAdmissionOperation("CREATE"),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: namespace,
						Labels:    map[string]string{"app": "test-app"},
					},
					Spec: corev1.PodSpec{
						SchedulerName: corev1.DefaultSchedulerName,
						NodeName:      "some-node",
						Containers: []corev1.Container{
							{Name: "test-container", Image: "test-image"},
						},
					},
				},
			},
			wantErr:      false,
			sched:        SchedulerName,
			wantNodeName: "",
		},
		{
			name: "PodWithNodeNameOnUpdateInManagedNamespace_preservesNodeName",
			args: args{
				ctx: contextWithAdmissionOperation("UPDATE"),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: namespace,
						Labels:    map[string]string{"app": "test-app"},
					},
					Spec: corev1.PodSpec{
						SchedulerName: corev1.DefaultSchedulerName,
						NodeName:      "some-node",
						Containers: []corev1.Container{
							{Name: "test-container", Image: "test-image"},
						},
					},
				},
			},
			wantErr:      false,
			sched:        SchedulerName,
			wantNodeName: "some-node",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{
				ManagedNamespaces: []string{namespace},
				SchedulerName:     SchedulerName,
			}

			if err := r.Default(tt.args.ctx, tt.args.pod); (err != nil) != tt.wantErr {
				t.Errorf("PodAdmission.Default() error = %v, wantErr %v", err, tt.wantErr)
			}

			// Verify the schedulerName remains "existing-scheduler"
			if tt.args.pod.Spec.SchedulerName != tt.sched {
				t.Errorf("PodAdmission.Default() scheduler = %s, want scheduler %s", tt.args.pod.Spec.SchedulerName, tt.sched)
			}
			if tt.args.pod.Spec.NodeName != tt.wantNodeName {
				t.Errorf("PodAdmission.Default() nodeName = %q, want %q", tt.args.pod.Spec.NodeName, tt.wantNodeName)
			}
		})
	}
}

// TestPodAdmission_DefaultTolerations asserts admission is what puts the
// bridged-node toleration on pods this scheduler will place. The scheduler
// cannot add it later because the pods it is handed are owned by its informer
// cache.
func TestPodAdmission_DefaultTolerations(t *testing.T) {
	bridged := *utils.NewTolerationNodeBridged(SchedulerName)
	otherToleration := corev1.Toleration{
		Key:      "example.com/other",
		Operator: corev1.TolerationOpExists,
	}

	podIn := func(ns, schedulerName string, tolerations ...corev1.Toleration) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "test-pod", Namespace: ns},
			Spec: corev1.PodSpec{
				SchedulerName: schedulerName,
				Tolerations:   tolerations,
			},
		}
	}

	tests := []struct {
		name string
		pod  *corev1.Pod
		want []corev1.Toleration
	}{
		{
			name: "managed namespace gets the toleration",
			pod:  podIn(namespace, corev1.DefaultSchedulerName),
			want: []corev1.Toleration{bridged},
		},
		{
			name: "pod selecting the scheduler outside a managed namespace gets the toleration",
			pod:  podIn("other", SchedulerName),
			want: []corev1.Toleration{bridged},
		},
		{
			name: "existing tolerations are preserved",
			pod:  podIn(namespace, corev1.DefaultSchedulerName, otherToleration),
			want: []corev1.Toleration{otherToleration, bridged},
		},
		{
			name: "the toleration is not duplicated",
			pod:  podIn(namespace, corev1.DefaultSchedulerName, bridged),
			want: []corev1.Toleration{bridged},
		},
		{
			name: "pod left to another scheduler is untouched",
			pod:  podIn(namespace, "other-scheduler"),
			want: nil,
		},
		{
			name: "pod outside a managed namespace is untouched",
			pod:  podIn("other", corev1.DefaultSchedulerName),
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{
				ManagedNamespaces: []string{namespace},
				SchedulerName:     SchedulerName,
			}
			if err := r.Default(context.TODO(), tt.pod); err != nil {
				t.Fatalf("PodAdmission.Default() error = %v", err)
			}
			if !reflect.DeepEqual(tt.pod.Spec.Tolerations, tt.want) {
				t.Errorf("PodAdmission.Default() tolerations = %v, want %v", tt.pod.Spec.Tolerations, tt.want)
			}
		})
	}
}

// contextWithAdmissionOperation returns a context with an admission request for the given operation.
func contextWithAdmissionOperation(op string) context.Context {
	req := admission.Request{}
	reflect.ValueOf(&req).Elem().FieldByName("Operation").SetString(op)
	return admission.NewContextWithRequest(context.TODO(), req)
}

// contextWithAdmissionSubresource returns a context with an admission request for the given subresource.
func contextWithAdmissionSubresource(subresource string) context.Context {
	req := admission.Request{}
	reflect.ValueOf(&req).Elem().FieldByName("SubResource").SetString(subresource)
	return admission.NewContextWithRequest(context.TODO(), req)
}

func TestPodAdmission_ValidateCreate(t *testing.T) {
	topologySpreadConstraint := corev1.TopologySpreadConstraint{
		MaxSkew:           1,
		TopologyKey:       "example.com/nonexistent",
		WhenUnsatisfiable: corev1.DoNotSchedule,
		LabelSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"app": "topology-test"},
		},
	}
	type fields struct {
		SchedulerName     string
		ManagedNamespaces []string
	}
	type args struct {
		ctx context.Context
		pod *corev1.Pod
	}
	tests := []struct {
		name                string
		fields              fields
		args                args
		want                admission.Warnings
		wantWarningContains string
		wantErr             bool
		wantErrContains     string
	}{
		{
			name: "PodWithDefaultNamespace is ignored",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: metav1.NamespaceDefault,
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithJobID",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithNode",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationExternalJobNode: "foo",
						},
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithValidTimeLimit",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationTimeLimit: "1-12:00:00",
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithInvalidTimeLimit",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationTimeLimit: "1.5h",
						},
					},
				},
			},
			want:            nil,
			wantErr:         true,
			wantErrContains: wellknown.AnnotationTimeLimit,
		},
		{
			name: "PodWithInvalidSegmentSize",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationSegment: "65534",
						},
					},
				},
			},
			want:            nil,
			wantErr:         true,
			wantErrContains: wellknown.AnnotationSegment,
		},
		{
			name: "PodWithIndivisibleSegmentCount",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationSegment:  "4",
							wellknown.AnnotationMinNodes: "6",
							wellknown.AnnotationMaxNodes: "6",
						},
					},
				},
			},
			want:            nil,
			wantErr:         true,
			wantErrContains: "node count 6",
		},
		{
			name: "PodWithResourceClaim",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
					},
					Spec: corev1.PodSpec{
						ResourceClaims: []corev1.PodResourceClaim{
							{Name: "gpu"},
						},
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithTopologySpreadConstraint",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{
						TopologySpreadConstraints: []corev1.TopologySpreadConstraint{
							topologySpreadConstraint,
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithEmptyTopologySpreadConstraints",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{
						TopologySpreadConstraints: []corev1.TopologySpreadConstraint{},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithRequiredNodeAffinity",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{
						Affinity: &corev1.Affinity{
							NodeAffinity: &corev1.NodeAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
									NodeSelectorTerms: []corev1.NodeSelectorTerm{
										{
											MatchExpressions: []corev1.NodeSelectorRequirement{
												{Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"rack-a"}},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithPreferredNodeAffinity",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{
						Affinity: &corev1.Affinity{
							NodeAffinity: &corev1.NodeAffinity{
								PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{
									{
										Weight: 1,
										Preference: corev1.NodeSelectorTerm{
											MatchExpressions: []corev1.NodeSelectorRequirement{
												{Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"rack-a"}},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithRequiredPodAntiAffinity",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{
						Affinity: &corev1.Affinity{
							PodAntiAffinity: &corev1.PodAntiAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{
									{
										TopologyKey: "kubernetes.io/hostname",
										LabelSelector: &metav1.LabelSelector{
											MatchLabels: map[string]string{"app": "example"},
										},
									},
								},
							},
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithUnsupportedDRAClass",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								"deviceclass.resource.kubernetes.io/other.gpu.example.com": resource.MustParse("1"),
							},
							Limits: corev1.ResourceList{
								"deviceclass.resource.kubernetes.io/other.gpu.example.com": resource.MustParse("1"),
							},
						},
					}}},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithUnsupportedDRAClassInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec: corev1.PodSpec{
						SchedulerName: "other-scheduler",
						InitContainers: []corev1.Container{{
							Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
								"deviceclass.resource.kubernetes.io/other.gpu.example.com": resource.MustParse("1"),
							}},
						}},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithoutLabelOrAnnotation",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithSchedulerNameInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
					},
					Spec: corev1.PodSpec{
						SchedulerName: SchedulerName,
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithSchedulerNameAndJobIDInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: SchedulerName,
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithSchedulerNameAndResourceClaimInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
					},
					Spec: corev1.PodSpec{
						SchedulerName: SchedulerName,
						ResourceClaims: []corev1.PodResourceClaim{
							{
								Name: "gpu",
							},
						},
					},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithSchedulerNameAndTopologySpreadConstraintInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec: corev1.PodSpec{
						SchedulerName: SchedulerName,
						TopologySpreadConstraints: []corev1.TopologySpreadConstraint{
							topologySpreadConstraint,
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithTopologySpreadConstraintAndDifferentSchedulerInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec: corev1.PodSpec{
						SchedulerName: "other-scheduler",
						TopologySpreadConstraints: []corev1.TopologySpreadConstraint{
							topologySpreadConstraint,
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithDifferentSchedulerInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				pod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: "other-scheduler",
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{
				Client:            fake.NewClientBuilder().WithScheme(scheme.Scheme).Build(),
				SchedulerName:     tt.fields.SchedulerName,
				ManagedNamespaces: tt.fields.ManagedNamespaces,
			}
			got, err := r.ValidateCreate(tt.args.ctx, tt.args.pod)
			if (err != nil) != tt.wantErr {
				t.Errorf("PodAdmission.ValidateCreate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErrContains != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrContains) {
					t.Errorf("PodAdmission.ValidateCreate() error = %v, want error containing %q", err, tt.wantErrContains)
				}
				return
			}
			if tt.wantWarningContains != "" {
				if len(got) != 1 || !strings.Contains(got[0], tt.wantWarningContains) {
					t.Errorf("PodAdmission.ValidateCreate() = %v, want warning containing %q", got, tt.wantWarningContains)
				}
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PodAdmission.ValidateCreate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPodAdmission_ValidateCreate_DRA(t *testing.T) {
	const deviceClassName = "gpu.example.com"
	deviceResource := corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + deviceClassName)
	validClass := func() *resourcev1.DeviceClass {
		return &resourcev1.DeviceClass{
			ObjectMeta: metav1.ObjectMeta{
				Name: deviceClassName,
			},
			Spec: resourcev1.DeviceClassSpec{
				Selectors: []resourcev1.DeviceSelector{{
					CEL: &resourcev1.CELDeviceSelector{
						Expression: `device.driver == 'gpu.example.com'`,
					},
				}},
			},
		}
	}
	newAdmission := func(classes ...*resourcev1.DeviceClass) *PodAdmission {
		objects := make([]runtime.Object, 0, len(classes))
		for _, class := range classes {
			objects = append(objects, class)
		}
		return &PodAdmission{
			DRARegistry:       testutils.DRARegistryWithExampleGPU(),
			Client:            fake.NewClientBuilder().WithScheme(scheme.Scheme).WithRuntimeObjects(objects...).Build(),
			SchedulerName:     SchedulerName,
			ManagedNamespaces: []string{namespace},
		}
	}
	newPod := func() *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "work"}},
			},
		}
	}

	for _, tc := range []struct {
		name        string
		count       string
		annotations map[string]string
		unsupported bool
		want        string
	}{
		{name: "alias", count: "2"},
		{name: "zero alias", count: "0", want: "must be greater than zero"},
		{name: "alias GRES override", count: "2", annotations: map[string]string{wellknown.AnnotationGres: "gpu:4"}, want: "conflicts with DRA resource"},
		{name: "unsupported alias profile stays on device-plugin path", count: "2", unsupported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newPod()
			pod.Annotations = tc.annotations
			pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{"example.com/gpu": resource.MustParse(tc.count)}
			class := validClass()
			class.Spec.ExtendedResourceName = ptr.To("example.com/gpu")
			admission := newAdmission(class)
			if tc.unsupported {
				admission.DRARegistry = nil
			}
			_, err := admission.ValidateCreate(context.Background(), pod)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("ValidateCreate() = %v, want %q", err, tc.want)
			}
			if _, exists := pod.Spec.Containers[0].Resources.Requests["example.com/gpu"]; !exists {
				t.Fatal("admission changed the Pod resource name")
			}
		})
	}

	t.Run("example GPU requires configuration", func(t *testing.T) {
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("1"),
		}
		admission := newAdmission(validClass())
		admission.DRARegistry = nil
		_, err := admission.ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), "selector does not match a supported device profile") {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want unsupported profile error", err)
		}
	})

	t.Run("request in app container", func(t *testing.T) {
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("1"),
		}
		warnings, err := newAdmission(validClass()).ValidateCreate(context.Background(), pod)
		if err != nil {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("zero DeviceClass request", func(t *testing.T) {
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("0"),
		}
		warnings, err := newAdmission(validClass()).ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), `container "work" resource request "deviceclass.resource.kubernetes.io/gpu.example.com" must be greater than zero`) {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want positive quantity error", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("zero DeviceClass limit in init container", func(t *testing.T) {
		pod := newPod()
		pod.Spec.InitContainers = []corev1.Container{{
			Name: "init",
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
				deviceResource: resource.MustParse("0"),
			}},
		}}
		warnings, err := newAdmission(validClass()).ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), `container "init" resource limit "deviceclass.resource.kubernetes.io/gpu.example.com" must be greater than zero`) {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want positive quantity error", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("zero pod-level CPU request", func(t *testing.T) {
		pod := newPod()
		pod.Spec.Resources = &corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("0"),
		}}
		warnings, err := newAdmission().ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), `pod resource request "cpu" must be greater than zero`) {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want positive quantity error", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("CPU profile request", func(t *testing.T) {
		cpuClass := &resourcev1.DeviceClass{
			ObjectMeta: metav1.ObjectMeta{Name: nodeinfo.DraDriverCpu},
			Spec: resourcev1.DeviceClassSpec{
				Selectors: []resourcev1.DeviceSelector{{
					CEL: &resourcev1.CELDeviceSelector{Expression: `device.driver == "dra.cpu"`},
				}},
			},
		}
		pod := newPod()
		pod.Annotations = map[string]string{wellknown.AnnotationExclusive: "false"}
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + nodeinfo.DraDriverCpu): resource.MustParse("1"),
		}
		warnings, err := newAdmission(cpuClass).ValidateCreate(context.Background(), pod)
		if err != nil {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("CPU profile alias", func(t *testing.T) {
		const alias = "my-cpus"
		cpuClass := &resourcev1.DeviceClass{
			ObjectMeta: metav1.ObjectMeta{Name: alias},
			Spec: resourcev1.DeviceClassSpec{
				Selectors: []resourcev1.DeviceSelector{{
					CEL: &resourcev1.CELDeviceSelector{Expression: `device.driver == "dra.cpu"`},
				}},
			},
		}
		pod := newPod()
		pod.Annotations = map[string]string{wellknown.AnnotationExclusive: "false"}
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + alias): resource.MustParse("1"),
		}
		warnings, err := newAdmission(cpuClass).ValidateCreate(context.Background(), pod)
		if err != nil {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("native CPU with core-bitmap alias", func(t *testing.T) {
		const alias = "my-cpus"
		cpuClass := &resourcev1.DeviceClass{
			ObjectMeta: metav1.ObjectMeta{Name: alias},
			Spec: resourcev1.DeviceClassSpec{Selectors: []resourcev1.DeviceSelector{{
				CEL: &resourcev1.CELDeviceSelector{Expression: `device.driver == "dra.cpu"`},
			}}},
		}
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("1"),
			corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + alias): resource.MustParse("1"),
		}
		warnings, err := newAdmission(cpuClass).ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), `core-bitmap DeviceClass "my-cpus"`) {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want native/core-bitmap conflict", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("limit in init container", func(t *testing.T) {
		pod := newPod()
		pod.Spec.InitContainers = []corev1.Container{{
			Name: "init",
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
				deviceResource: resource.MustParse("1"),
			}},
		}}
		warnings, err := newAdmission(validClass()).ValidateCreate(context.Background(), pod)
		if err != nil {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("missing class", func(t *testing.T) {
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("1"),
		}
		warnings, err := newAdmission().ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), `DeviceClass "gpu.example.com" was not found`) {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want missing DeviceClass error", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("non-canonical selector", func(t *testing.T) {
		class := validClass()
		class.Spec.Selectors[0].CEL.Expression = `device.driver == "gpu.example.com"`
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("1"),
		}
		warnings, err := newAdmission(class).ValidateCreate(context.Background(), pod)
		if err == nil || !strings.Contains(err.Error(), "does not match a supported device profile") {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v, want selector mismatch error", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})

	t.Run("class configuration", func(t *testing.T) {
		class := validClass()
		class.Spec.Config = []resourcev1.DeviceClassConfiguration{{
			DeviceConfiguration: resourcev1.DeviceConfiguration{
				Opaque: &resourcev1.OpaqueDeviceConfiguration{
					Driver: "gpu.example.com",
					Parameters: runtime.RawExtension{
						Raw: []byte(`{"enabled":true}`),
					},
				},
			},
		}}
		pod := newPod()
		pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
			deviceResource: resource.MustParse("1"),
		}
		warnings, err := newAdmission(class).ValidateCreate(context.Background(), pod)
		if err != nil {
			t.Fatalf("PodAdmission.ValidateCreate() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("PodAdmission.ValidateCreate() warnings = %v, want none", warnings)
		}
	})
}

func TestPodAdmission_ExclusiveCPU(t *testing.T) {
	const alias = "my-cpus"
	classes := []*resourcev1.DeviceClass{
		{ObjectMeta: metav1.ObjectMeta{Name: nodeinfo.DraDriverCpu}},
		{ObjectMeta: metav1.ObjectMeta{Name: alias}},
	}
	for _, class := range classes {
		class.Spec.Selectors = []resourcev1.DeviceSelector{{
			CEL: &resourcev1.CELDeviceSelector{Expression: `device.driver == "dra.cpu"`},
		}}
	}
	r := &PodAdmission{
		Client:        fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(classes[0], classes[1]).Build(),
		SchedulerName: SchedulerName, ManagedNamespaces: []string{namespace},
	}
	for _, tt := range []struct {
		name, exclusive, class, source string
		wantErr                        bool
	}{
		{name: "default is exclusive", class: nodeinfo.DraDriverCpu, wantErr: true},
		{name: "explicit exclusive", exclusive: "true", class: nodeinfo.DraDriverCpu, wantErr: true},
		{name: "alias", class: alias, wantErr: true},
		{name: "init limit", class: alias, source: "init", wantErr: true},
		{name: "unknown value stays exclusive", exclusive: "no", class: alias, wantErr: true},
		{name: "non-exclusive", exclusive: "false", class: nodeinfo.DraDriverCpu},
		{name: "normalized false", exclusive: " FALSE ", class: alias},
		{name: "native CPU", source: "native"},
		{name: "no CPU request"},
		{name: "unmanaged pod", class: alias, source: "unmanaged"},
		{name: "explicit scheduler outside managed namespace", class: alias, source: "explicit", wantErr: true},
		{name: "controller policy is checked by scheduler", class: alias, source: "controller"},
		{name: "PodGroup policy is checked by scheduler", class: alias, source: "podgroup"},
		{name: "coscheduling policy is checked by scheduler", class: alias, source: "coscheduling"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Annotations: map[string]string{}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "work"}}},
			}
			if tt.exclusive != "" {
				pod.Annotations[wellknown.AnnotationExclusive] = tt.exclusive
			}
			if tt.class != "" {
				pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
					corev1.ResourceName(resourcev1.ResourceDeviceClassPrefix + tt.class): resource.MustParse("1"),
				}
			}
			switch tt.source {
			case "init":
				pod.Spec.InitContainers = pod.Spec.Containers
				pod.Spec.Containers = nil
				pod.Spec.InitContainers[0].Resources.Limits = pod.Spec.InitContainers[0].Resources.Requests
				pod.Spec.InitContainers[0].Resources.Requests = nil
			case "native":
				pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
			case "unmanaged", "explicit":
				pod.Namespace = "unmanaged"
				if tt.source == "explicit" {
					pod.Spec.SchedulerName = SchedulerName
				}
			case "controller":
				pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "job", Controller: ptr.To(true)}}
			case "podgroup":
				pod.Spec.SchedulingGroup = &corev1.PodSchedulingGroup{PodGroupName: ptr.To("group")}
			case "coscheduling":
				pod.Labels = map[string]string{sched.PodGroupLabel: "group"}
			}
			_, err := r.ValidateCreate(context.Background(), pod)
			if (err != nil) != tt.wantErr || (tt.wantErr && !errors.Is(err, dra.ErrExclusiveCPUAllocation)) {
				t.Fatalf("ValidateCreate() = %v, want exclusive CPU rejection: %v", err, tt.wantErr)
			}
			oldPod := pod.DeepCopy()
			oldPod.Annotations[wellknown.AnnotationExclusive] = "false"
			_, err = r.ValidateUpdate(contextWithAdmissionOperation("UPDATE"), oldPod, pod)
			if (err != nil) != tt.wantErr || (tt.wantErr && !errors.Is(err, dra.ErrExclusiveCPUAllocation)) {
				t.Fatalf("ValidateUpdate() = %v, want exclusive CPU rejection: %v", err, tt.wantErr)
			}
		})
	}
}

func TestPodAdmission_ValidateUpdate(t *testing.T) {
	type fields struct {
		SchedulerName     string
		ManagedNamespaces []string
	}
	type args struct {
		ctx    context.Context
		oldPod *corev1.Pod
		newPod *corev1.Pod
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		want    admission.Warnings
		wantErr bool
	}{
		{
			name: "PodWithDefaultNamespace is ignored",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource(""),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: metav1.NamespaceDefault,
					},
				},
				newPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: metav1.NamespaceDefault,
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PendingPodCanChange",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource(""),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
					},
				},
				newPod: &corev1.Pod{
					Status: corev1.PodStatus{
						Phase: corev1.PodPending,
					},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "ManagedPodWithoutAdmissionRequestFails",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
				},
				newPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "ManagedPodCannotResize",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource("resize"),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
				},
				newPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "PodWithSchedulerNameCannotResizeInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource("resize"),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec:       corev1.PodSpec{SchedulerName: SchedulerName},
				},
				newPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec:       corev1.PodSpec{SchedulerName: SchedulerName},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "UnmanagedPodCanResize",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource("resize"),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec:       corev1.PodSpec{SchedulerName: "other-scheduler"},
				},
				newPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "unmanaged-ns"},
					Spec:       corev1.PodSpec{SchedulerName: "other-scheduler"},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "RunningPodCanChangeJobID",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource(""),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
				},
				newPod: &corev1.Pod{
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "2",
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "RunningPodCanChangeNode",
			fields: fields{
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: contextWithAdmissionSubresource(""),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationExternalJobNode: "node1",
						},
					},
				},
				newPod: &corev1.Pod{
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Annotations: map[string]string{
							wellknown.AnnotationExternalJobNode: "node2",
						},
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
		{
			name: "PodWithDifferentSchedulerInUnmanagedNamespace",
			fields: fields{
				SchedulerName:     SchedulerName,
				ManagedNamespaces: []string{namespace},
			},
			args: args{
				ctx: context.TODO(),
				oldPod: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "1",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: "other-scheduler",
					},
				},
				newPod: &corev1.Pod{
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
					},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: "unmanaged-ns",
						Labels: map[string]string{
							wellknown.LabelExternalJobId: "2",
						},
					},
					Spec: corev1.PodSpec{
						SchedulerName: "other-scheduler",
					},
				},
			},
			want:    nil,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{
				SchedulerName:     tt.fields.SchedulerName,
				ManagedNamespaces: tt.fields.ManagedNamespaces,
			}
			got, err := r.ValidateUpdate(tt.args.ctx, tt.args.oldPod, tt.args.newPod)
			if (err != nil) != tt.wantErr {
				t.Errorf("PodAdmission.ValidateUpdate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PodAdmission.ValidateUpdate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPodAdmission_ValidateDelete(t *testing.T) {
	type fields struct {
		SchedulerName     string
		ManagedNamespaces []string
	}
	type args struct {
		ctx context.Context
		pod *corev1.Pod
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		want    admission.Warnings
		wantErr bool
	}{
		{
			name:    "NoopDelete",
			want:    nil,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &PodAdmission{
				SchedulerName:     tt.fields.SchedulerName,
				ManagedNamespaces: tt.fields.ManagedNamespaces,
			}
			got, err := r.ValidateDelete(tt.args.ctx, tt.args.pod)
			if (err != nil) != tt.wantErr {
				t.Errorf("PodAdmission.ValidateDelete() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PodAdmission.ValidateDelete() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPodAdmission_NamespaceSelector(t *testing.T) {
	tests := []struct {
		name                     string
		managedNamespaceSelector *metav1.LabelSelector
		managedNamespaces        []string
		namespace                *corev1.Namespace
		pod                      *corev1.Pod
		expectedManaged          bool
	}{
		{
			name: "namespace matches selector",
			managedNamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"managed": "true"},
			},
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "managed-ns",
					Labels: map[string]string{"managed": "true"},
				},
			},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "managed-ns",
				},
				Spec: corev1.PodSpec{
					SchedulerName: corev1.DefaultSchedulerName,
				},
			},
			expectedManaged: true,
		},
		{
			name: "namespace does not match selector",
			managedNamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"managed": "true"},
			},
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "unmanaged-ns",
					Labels: map[string]string{"managed": "false"},
				},
			},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "unmanaged-ns",
				},
				Spec: corev1.PodSpec{
					SchedulerName: corev1.DefaultSchedulerName,
				},
			},
			expectedManaged: false,
		},
		{
			name:              "selector is nil, fallback to managedNamespaces",
			managedNamespaces: []string{"managed-ns"},
			namespace: &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: "managed-ns",
				},
			},
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "managed-ns",
				},
				Spec: corev1.PodSpec{
					SchedulerName: corev1.DefaultSchedulerName,
				},
			},
			expectedManaged: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeClient := fake.NewClientBuilder().WithRuntimeObjects(tt.namespace).Build()
			r := &PodAdmission{
				Client:                   fakeClient,
				SchedulerName:            SchedulerName,
				ManagedNamespaces:        tt.managedNamespaces,
				ManagedNamespaceSelector: tt.managedNamespaceSelector,
			}

			err := r.Default(context.TODO(), tt.pod)
			if err != nil {
				t.Fatalf("Default() returned an unexpected error: %v", err)
			}

			if tt.expectedManaged {
				if tt.pod.Spec.SchedulerName != SchedulerName {
					t.Errorf("expected scheduler name to be %q, but got %q", SchedulerName, tt.pod.Spec.SchedulerName)
				}
			} else {
				if tt.pod.Spec.SchedulerName == SchedulerName {
					t.Errorf("scheduler name is %q, but should not be", SchedulerName)
				}
			}
		})
	}
}

func TestValidateConstraintsAnnotation(t *testing.T) {
	tests := []struct {
		name        string
		constraints *string
		wantErr     bool
	}{
		{name: "no annotation"},
		{name: "empty", constraints: ptr.To("")},
		{name: "single feature", constraints: ptr.To("gpu")},
		{name: "AND OR with parentheses", constraints: ptr.To("gpu&(rack-a|rack-b)")},
		{name: "top-level OR", constraints: ptr.To("rack1|rack2")},
		{name: "matching OR brackets", constraints: ptr.To("[rack1|rack2]")},
		{name: "bracketed counts", constraints: ptr.To("[a100*2&h100*1]")},
		{name: "bare feature count", constraints: ptr.To("rack1*2"), wantErr: true},
		{name: "top-level OR with parentheses", constraints: ptr.To("(a&b)|(c&d)"), wantErr: true},
		{name: "nested parentheses", constraints: ptr.To("a&(b&(c|d))"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{}
			if tt.constraints != nil {
				pod.Annotations = map[string]string{wellknown.AnnotationConstraints: *tt.constraints}
			}
			err := validateConstraintsAnnotation(pod)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateConstraintsAnnotation() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
