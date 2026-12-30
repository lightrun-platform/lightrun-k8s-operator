package controller

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	agentsv1beta "github.com/lightrun-platform/lightrun-k8s-operator/api/v1beta"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	imgTimeout    = 20 * time.Second
	imgInterval   = 250 * time.Millisecond
	imgSecretName = "image-ownership-secret"
	imgAppImage   = "busybox:1.36"
	imgStaleImage = "busybox:stale"
	imgNewImage   = "busybox:new"
)

func imgBothWorkloads(name string) []TableEntry {
	return []TableEntry{
		Entry("Deployment", "img-"+name+"-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-"+name+"-sts", agentsv1beta.WorkloadTypeStatefulSet),
	}
}

func imgWorkload(name string, wt agentsv1beta.WorkloadType) client.Object {
	meta := metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault}
	labels := map[string]string{"app": name}
	selector := &metav1.LabelSelector{MatchLabels: labels}
	template := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: labels},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: imgAppImage}}},
	}
	if wt == agentsv1beta.WorkloadTypeStatefulSet {
		return &appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{ServiceName: name, Selector: selector, Template: template}}
	}
	return &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Selector: selector, Template: template}}
}

func imgPodSpec(workload client.Object) *corev1.PodSpec {
	if s, ok := workload.(*appsv1.StatefulSet); ok {
		return &s.Spec.Template.Spec
	}
	return &workload.(*appsv1.Deployment).Spec.Template.Spec
}

func imgKindAndManager(workload client.Object) (string, string) {
	if _, ok := workload.(*appsv1.StatefulSet); ok {
		return "StatefulSet", "lightrun-controller"
	}
	return "Deployment", "lightrun-conrtoller"
}

func imgApply(ctx context.Context, workload client.Object, manager string, spec map[string]interface{}) error {
	kind, _ := imgKindAndManager(workload)
	u := &unstructured.Unstructured{Object: map[string]interface{}{"spec": spec}}
	u.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind(kind))
	u.SetName(workload.GetName())
	u.SetNamespace(workload.GetNamespace())
	return k8sClient.Patch(ctx, u, client.Apply, client.FieldOwner(manager), client.ForceOwnership)
}

func imgLegacyApply(ctx context.Context, workload client.Object, image string) {
	GinkgoHelper()
	_, manager := imgKindAndManager(workload)
	mounts := []interface{}{map[string]interface{}{"name": "lightrun-agent-init", "mountPath": "/lightrun"}}
	Expect(imgApply(ctx, workload, manager, map[string]interface{}{
		"template": map[string]interface{}{"spec": map[string]interface{}{
			"volumes":    []interface{}{map[string]interface{}{"name": "lightrun-agent-init", "emptyDir": map[string]interface{}{}}},
			"containers": []interface{}{map[string]interface{}{"name": "app", "image": image, "volumeMounts": mounts}},
		}},
	})).To(Succeed())
}

func imgUserApply(ctx context.Context, name string, wt agentsv1beta.WorkloadType, containerName string) error {
	workload := imgWorkload(name, wt)
	imgPodSpec(workload).Containers[0].Name = containerName
	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(workload)
	if err != nil {
		return err
	}
	spec := fields["spec"].(map[string]interface{})
	unstructured.RemoveNestedField(spec, "template", "metadata", "creationTimestamp")
	return imgApply(ctx, workload, "gitops", spec)
}

func imgCreate(ctx context.Context, workload client.Object) {
	GinkgoHelper()
	Expect(k8sClient.Create(ctx, workload)).To(Succeed())
	imgDeleteAfterTest(workload)
}

func imgDeleteAfterTest(workload client.Object) {
	DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
}

func imgRefresh(ctx context.Context, obj client.Object) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
}

func imgContainers(ctx context.Context, workload client.Object) map[string]string {
	GinkgoHelper()
	imgRefresh(ctx, workload)
	images := map[string]string{}
	for _, c := range imgPodSpec(workload).Containers {
		images[c.Name] = c.Image
	}
	return images
}

func imgOwners(workload client.Object, field ...string) []string {
	GinkgoHelper()
	owners := []string{}
	for _, entry := range workload.GetManagedFields() {
		var fields map[string]interface{}
		Expect(json.Unmarshal(entry.FieldsV1.Raw, &fields)).To(Succeed())
		_, found, err := unstructured.NestedFieldNoCopy(fields, append([]string{"f:spec", "f:template", "f:spec", "f:containers", `k:{"name":"app"}`}, field...)...)
		Expect(err).NotTo(HaveOccurred())
		if found {
			owners = append(owners, entry.Manager)
		}
	}
	return owners
}

func imgCreateAgent(ctx context.Context, name, workload string, wt agentsv1beta.WorkloadType, selector ...string) *agentsv1beta.LightrunJavaAgent {
	GinkgoHelper()
	agent := &agentsv1beta.LightrunJavaAgent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault},
		Spec: agentsv1beta.LightrunJavaAgentSpec{
			WorkloadName:      workload,
			WorkloadType:      wt,
			SecretName:        imgSecretName,
			ServerHostname:    "example.lightrun.com",
			AgentName:         "image-ownership-agent",
			AgentTags:         []string{"image-ownership"},
			AgentEnvVarName:   "JAVA_TOOL_OPTIONS",
			ContainerSelector: selector,
			InitContainer: agentsv1beta.InitContainer{
				Image:                 "lightruncom/lightrun-init-agent:latest",
				SharedVolumeName:      "lightrun-agent-init",
				SharedVolumeMountPath: "/lightrun",
			},
		},
	}
	Expect(k8sClient.Create(ctx, agent)).To(Succeed())
	DeferCleanup(imgDeleteAgent, agent)
	return agent
}

func imgStartAgent(ctx context.Context, name string, wt agentsv1beta.WorkloadType, selector ...string) *agentsv1beta.LightrunJavaAgent {
	GinkgoHelper()
	agent := imgCreateAgent(ctx, name, name, wt, selector...)
	_, err := imgReconcile(ctx, k8sClient, agent)
	Expect(err).NotTo(HaveOccurred())
	return agent
}

func imgDeleteAgent(ctx context.Context, agent *agentsv1beta.LightrunJavaAgent) {
	GinkgoHelper()
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, agent))).To(Succeed())
	Eventually(func() error {
		_, err := imgReconcile(ctx, k8sClient, agent)
		return err
	}, imgTimeout, imgInterval).Should(Succeed())
	Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent))).To(BeTrue())
}

func imgSelect(ctx context.Context, agent *agentsv1beta.LightrunJavaAgent, selector ...string) {
	GinkgoHelper()
	imgRefresh(ctx, agent)
	agent.Spec.ContainerSelector = selector
	Expect(k8sClient.Update(ctx, agent)).To(Succeed())
}

func imgSetOwner(ctx context.Context, workload client.Object, owner string) {
	GinkgoHelper()
	imgRefresh(ctx, workload)
	annotations := workload.GetAnnotations()
	annotations[annotationAgentName] = owner
	workload.SetAnnotations(annotations)
	Expect(k8sClient.Update(ctx, workload)).To(Succeed())
}

func imgReconcile(ctx context.Context, c client.Client, agent client.Object) (ctrl.Result, error) {
	reconciler := &LightrunJavaAgentReconciler{Client: c, Scheme: k8sClient.Scheme(), Log: logger}
	return reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)})
}

func imgExpectAgent(c corev1.Container) {
	GinkgoHelper()
	Expect(c.VolumeMounts).To(HaveLen(1))
	Expect(c.Env).To(HaveLen(1))
}

func imgExpectNoAgent(c corev1.Container) {
	GinkgoHelper()
	Expect(c.VolumeMounts).To(BeEmpty())
	Expect(c.Env).To(BeEmpty())
}

type imgStaleReadClient struct {
	client.Client
	stale client.Object
}

func (c *imgStaleReadClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	switch target := obj.(type) {
	case *appsv1.Deployment:
		if stale, ok := c.stale.(*appsv1.Deployment); ok {
			stale.DeepCopyInto(target)
			return nil
		}
	case *appsv1.StatefulSet:
		if stale, ok := c.stale.(*appsv1.StatefulSet); ok {
			stale.DeepCopyInto(target)
			return nil
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

type imgApplyHookClient struct {
	client.Client
	before func()
	after  func()
}

func (c *imgApplyHookClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	isWorkloadApply := patch.Type() == types.ApplyPatchType && obj.GetObjectKind().GroupVersionKind().Group == appsv1.GroupName
	if isWorkloadApply && c.before != nil {
		c.before()
	}
	err := c.Client.Patch(ctx, obj, patch, opts...)
	if isWorkloadApply && c.after != nil {
		c.after()
	}
	return err
}

var _ = Describe("Application container image ownership", func() {
	ctx := context.Background()

	BeforeEach(func() {
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: imgSecretName, Namespace: metav1.NamespaceDefault},
			StringData: map[string]string{"lightrun_key": "k", "pinned_cert_hash": "h"},
		}))).To(Succeed())
	})

	DescribeTable("does not own the app container",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			_, manager := imgKindAndManager(workload)
			imgCreate(ctx, workload)
			imgStartAgent(ctx, name, wt, "app")

			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
			Expect(imgOwners(workload)).NotTo(ContainElement(manager))
		},
		imgBothWorkloads("own"),
	)

	DescribeTable("releases an image co-owned by an older operator version",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			_, manager := imgKindAndManager(workload)
			imgCreate(ctx, workload)
			imgLegacyApply(ctx, workload, imgAppImage)
			imgRefresh(ctx, workload)
			Expect(imgOwners(workload, "f:image")).To(HaveLen(2))

			agent := imgStartAgent(ctx, name, wt, "app")
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
			Expect(imgOwners(workload, "f:image")).To(And(HaveLen(1), Not(ContainElement(manager))))

			imgDeleteAgent(ctx, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
		},
		imgBothWorkloads("shared"),
	)

	DescribeTable("releases an image owned only by an older operator version",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			_, manager := imgKindAndManager(workload)
			imgCreate(ctx, workload)
			imgLegacyApply(ctx, workload, imgStaleImage)
			imgRefresh(ctx, workload)
			Expect(imgOwners(workload, "f:image")).To(ConsistOf(manager))

			imgStartAgent(ctx, name, wt, "app")
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgStaleImage}))
			Expect(imgOwners(workload, "f:image")).To(BeEmpty())
			Expect(imgOwners(workload)).NotTo(ContainElement(manager))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
		},
		imgBothWorkloads("sole"),
	)

	DescribeTable("finishes CR deletion when an older operator version is the only owner of the image",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			imgLegacyApply(ctx, workload, imgStaleImage)

			imgDeleteAgent(ctx, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgStaleImage}))
			Expect(imgOwners(workload, "f:image")).To(BeEmpty())
		},
		imgBothWorkloads("sole-del"),
	)

	DescribeTable("finishes CR deletion when an older operator version added the mount but not the env var",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			userEnv := corev1.EnvVar{Name: "JAVA_TOOL_OPTIONS", Value: "-Dlong=" + strings.Repeat("a", 1010)}
			imgPodSpec(workload).Containers[0].Env = []corev1.EnvVar{userEnv}
			imgCreate(ctx, workload)
			imgLegacyApply(ctx, workload, imgAppImage)
			agent := imgCreateAgent(ctx, name, name, wt, "app")
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(ContainSubstring("has more that 1024 chars")))
			imgRefresh(ctx, workload)
			Expect(workload.GetAnnotations()).NotTo(HaveKey(annotationPatchedEnvValue))
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(HaveLen(1))

			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Volumes).To(BeEmpty())
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(BeEmpty())
			Expect(imgPodSpec(workload).Containers[0].Env).To(ConsistOf(userEnv))
		},
		imgBothWorkloads("no-env"),
	)

	DescribeTable("allows a container rename before the selector is changed",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			Expect(imgUserApply(ctx, name, wt, "app")).To(Succeed())
			imgDeleteAfterTest(workload)
			agent := imgStartAgent(ctx, name, wt, "app")

			Expect(imgUserApply(ctx, name, wt, "renamed")).To(Succeed())
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(errNoMatchingContainer))
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])

			imgSelect(ctx, agent, "renamed")
			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
		},
		imgBothWorkloads("rename"),
	)

	DescribeTable("moves the agent when the volume name or mount path changes",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			for _, want := range []corev1.VolumeMount{
				{Name: "lightrun-agent-init", MountPath: "/moved"},
				{Name: "other-volume", MountPath: "/moved"},
				{Name: "third-volume", MountPath: "/lightrun"},
			} {
				imgRefresh(ctx, agent)
				agent.Spec.InitContainer.SharedVolumeName = want.Name
				agent.Spec.InitContainer.SharedVolumeMountPath = want.MountPath
				Expect(k8sClient.Update(ctx, agent)).To(Succeed())
				_, err := imgReconcile(ctx, k8sClient, agent)
				Expect(err).NotTo(HaveOccurred())
				imgRefresh(ctx, workload)
				container := imgPodSpec(workload).Containers[0]
				Expect(container.VolumeMounts).To(Equal([]corev1.VolumeMount{want}))
				Expect(container.Env).To(HaveLen(1))
				Expect(container.Env[0].Value).To(Equal("-agentpath:" + want.MountPath + "/agent/lightrun_agent.so"))
			}
			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			Expect(imgPodSpec(workload).Volumes).To(BeEmpty())
		},
		imgBothWorkloads("move"),
	)

	DescribeTable("allows a container rename after the selector is changed first",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			Expect(imgUserApply(ctx, name, wt, "app")).To(Succeed())
			imgDeleteAfterTest(workload)
			agent := imgStartAgent(ctx, name, wt, "app")

			imgSelect(ctx, agent, "renamed")
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(errNoMatchingContainer))
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
			imgExpectAgent(imgPodSpec(workload).Containers[0])

			Expect(imgUserApply(ctx, name, wt, "renamed")).To(Succeed())
			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
		},
		imgBothWorkloads("select"),
	)

	DescribeTable("does not touch a workload it never patched when no container matches",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			version := workload.GetResourceVersion()
			agent := imgCreateAgent(ctx, name, name, wt, "missing")

			applies := 0
			_, err := imgReconcile(ctx, &imgApplyHookClient{Client: k8sClient, before: func() { applies++ }}, agent)
			Expect(err).To(MatchError(errNoMatchingContainer))
			Expect(applies).To(BeZero())
			imgRefresh(ctx, workload)
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		imgBothWorkloads("never"),
	)

	DescribeTable("removes the agent env var and mount together from a container that is no longer selected",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage})
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app", "side")

			imgSelect(ctx, agent, "side")
			applies := 0
			_, err := imgReconcile(ctx, &imgApplyHookClient{Client: k8sClient, before: func() {
				applies++
				imgRefresh(ctx, workload)
				imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			}}, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(applies).To(Equal(1))
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			imgExpectAgent(imgPodSpec(workload).Containers[1])
		},
		imgBothWorkloads("deselect"),
	)

	DescribeTable("removes the mount from a container that is no longer selected when its env var was already reset",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage})
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app", "side")

			imgRefresh(ctx, workload)
			imgPodSpec(workload).Containers[0].Env = nil
			Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			imgSelect(ctx, agent, "side")
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			imgExpectAgent(imgPodSpec(workload).Containers[1])
		},
		imgBothWorkloads("reset"),
	)

	DescribeTable("keeps a user mount in a container that was never selected",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			userMount := corev1.VolumeMount{Name: "lightrun-agent-init", MountPath: "/lightrun"}
			spec.Volumes = []corev1.Volume{{Name: userMount.Name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage, VolumeMounts: []corev1.VolumeMount{userMount}})
			imgCreate(ctx, workload)

			agent := imgStartAgent(ctx, name, wt, "app")
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[1].VolumeMounts).To(ConsistOf(userMount))

			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			Expect(imgPodSpec(workload).Containers[1].VolumeMounts).To(ConsistOf(userMount))
		},
		imgBothWorkloads("sidecar"),
	)

	DescribeTable("removes the mount of an older operator version from a container deselected during the upgrade",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage})
			imgCreate(ctx, workload)
			imgLegacyApply(ctx, workload, imgAppImage)

			imgStartAgent(ctx, name, wt, "side")
			imgRefresh(ctx, workload)
			for _, c := range imgPodSpec(workload).Containers {
				if c.Name == "app" {
					imgExpectNoAgent(c)
				} else {
					imgExpectAgent(c)
				}
			}
		},
		imgBothWorkloads("up-desel"),
	)

	DescribeTable("does not re-add the old container from a stale read after a container rename",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgCreateAgent(ctx, name, name, wt, "app")
			stale := workload.DeepCopyObject().(client.Object)
			imgPodSpec(workload).Containers[0].Name = "renamed"
			Expect(k8sClient.Update(ctx, workload)).To(Succeed())

			_, err := imgReconcile(ctx, &imgStaleReadClient{Client: k8sClient, stale: stale}, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
			Expect(err).NotTo(HaveOccurred())
		},
		imgBothWorkloads("stale"),
	)

	DescribeTable("does not detach from a stale read after an image change",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			imgRefresh(ctx, workload)
			stale := workload.DeepCopyObject().(client.Object)
			imgPodSpec(workload).Containers[0].Image = imgNewImage
			Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			Expect(k8sClient.Delete(ctx, agent)).To(Succeed())

			result, err := imgReconcile(ctx, &imgStaleReadClient{Client: k8sClient, stale: stale}, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgNewImage}))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeTrue())
		},
		imgBothWorkloads("stale-del"),
	)

	DescribeTable("keeps an image changed between the apply and the env patch",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgCreateAgent(ctx, name, name, wt, "app")

			result, err := imgReconcile(ctx, &imgApplyHookClient{Client: k8sClient, after: func() {
				imgRefresh(ctx, workload)
				imgPodSpec(workload).Containers[0].Image = imgNewImage
				Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			}}, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgNewImage}))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeTrue())

			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgNewImage}))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
		},
		imgBothWorkloads("race"),
	)

	DescribeTable("does not change the workload when it is already patched",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			emptyEnv := []corev1.EnvVar{{Name: "JAVA_TOOL_OPTIONS"}}
			spec.Containers = append(spec.Containers, corev1.Container{Name: "unselected", Image: imgAppImage, Env: emptyEnv})
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			imgRefresh(ctx, workload)
			version := workload.GetResourceVersion()

			result, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeFalse())
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[1].Env).To(Equal(emptyEnv))
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		imgBothWorkloads("noop"),
	)

	DescribeTable("keeps a user mount of a volume with the same name as ours",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Volumes = []corev1.Volume{{Name: "lightrun-agent-init", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			userMount := corev1.VolumeMount{Name: "lightrun-agent-init", MountPath: "/other"}
			spec.Containers[0].VolumeMounts = []corev1.VolumeMount{userMount}
			imgCreate(ctx, workload)

			agent := imgStartAgent(ctx, name, wt, "app")
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(ConsistOf(userMount, corev1.VolumeMount{Name: "lightrun-agent-init", MountPath: "/lightrun"}))

			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(ConsistOf(userMount))
		},
		imgBothWorkloads("usermount"),
	)

	DescribeTable("does not replace a user mount at our mount path",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			userMount := corev1.VolumeMount{Name: "data", MountPath: "/lightrun"}
			spec.Containers[0].VolumeMounts = []corev1.VolumeMount{userMount}
			imgCreate(ctx, workload)
			version := workload.GetResourceVersion()

			agent := imgCreateAgent(ctx, name, name, wt, "app")
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(ContainSubstring(`container "app" already mounts volume "data" at /lightrun`)))
			imgRefresh(ctx, workload)
			Expect(workload.GetResourceVersion()).To(Equal(version))

			imgRefresh(ctx, agent)
			agent.Spec.InitContainer.SharedVolumeMountPath = "/lightrun-agent"
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())
			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(ConsistOf(userMount, corev1.VolumeMount{Name: "lightrun-agent-init", MountPath: "/lightrun-agent"}))

			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(ConsistOf(userMount))
		},
		imgBothWorkloads("path"),
	)

	DescribeTable("removes the agent env var when the user mounts another volume at our mount path",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgPodSpec(workload).Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")

			imgRefresh(ctx, workload)
			imgPodSpec(workload).Containers[0].VolumeMounts[0].Name = "data"
			Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(ContainSubstring("already mounts volume")))
			imgRefresh(ctx, workload)
			container := imgPodSpec(workload).Containers[0]
			Expect(container.Env).To(BeEmpty())
			Expect(container.VolumeMounts).To(ConsistOf(corev1.VolumeMount{Name: "data", MountPath: "/lightrun"}))
		},
		imgBothWorkloads("path-back"),
	)

	DescribeTable("leaves the workload alone when the deleted agent no longer owns it",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			owner := imgStartAgent(ctx, name, wt, "app")
			other := imgCreateAgent(ctx, name+"-other", name, wt, "app")
			other.Finalizers = []string{finalizerName}
			Expect(k8sClient.Update(ctx, other)).To(Succeed())
			imgRefresh(ctx, workload)
			Expect(workload.GetAnnotations()).To(HaveKeyWithValue(annotationAgentName, owner.Name))
			version := workload.GetResourceVersion()

			imgDeleteAgent(ctx, other)
			imgRefresh(ctx, workload)
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		imgBothWorkloads("owner"),
	)

	DescribeTable("restores a wrong owner annotation",
		func(name string, wt agentsv1beta.WorkloadType) {
			otherType := agentsv1beta.WorkloadTypeStatefulSet
			if wt == otherType {
				otherType = agentsv1beta.WorkloadTypeDeployment
			}
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			owner := imgStartAgent(ctx, name, wt, "app")
			waiting := imgCreateAgent(ctx, name+"-waiting", name, wt, "app")
			imgCreateAgent(ctx, name+"-other-name", name+"-other", wt, "app")
			imgCreateAgent(ctx, name+"-other-type", name, otherType, "app")
			otherNamespace := &agentsv1beta.LightrunJavaAgent{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-other-namespace", Namespace: metav1.NamespacePublic},
				Spec:       *owner.Spec.DeepCopy(),
			}
			Expect(k8sClient.Create(ctx, otherNamespace)).To(Succeed())
			imgDeleteAfterTest(otherNamespace)
			imgRefresh(ctx, workload)
			spec := imgPodSpec(workload).DeepCopy()

			for _, wrong := range []string{"missing", name + "-other-name", name + "-other-type", otherNamespace.Name} {
				By(wrong)
				imgSetOwner(ctx, workload, wrong)
				_, err := imgReconcile(ctx, k8sClient, waiting)
				Expect(err).To(MatchError(ContainSubstring("already patched")))
				_, err = imgReconcile(ctx, k8sClient, owner)
				Expect(err).NotTo(HaveOccurred())
				imgRefresh(ctx, workload)
				Expect(workload.GetAnnotations()).To(HaveKeyWithValue(annotationAgentName, owner.Name))
				Expect(imgPodSpec(workload)).To(Equal(spec))
			}
		},
		imgBothWorkloads("restore"),
	)

	DescribeTable("removes the agent on CR deletion when the owner annotation is wrong",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			imgSetOwner(ctx, workload, "missing")

			imgDeleteAgent(ctx, agent)
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			Expect(imgPodSpec(workload).InitContainers).To(BeEmpty())
			Expect(imgPodSpec(workload).Volumes).To(BeEmpty())
			Expect(workload.GetAnnotations()).NotTo(HaveKey(annotationAgentName))
		},
		imgBothWorkloads("wrong-delete"),
	)

	DescribeTable("keeps one owner when the annotation names another agent of the same workload",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			spec := imgPodSpec(workload)
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage})
			imgCreate(ctx, workload)
			first := imgStartAgent(ctx, name, wt, "app")
			second := imgCreateAgent(ctx, name+"-second", name, wt, "side")
			imgSetOwner(ctx, workload, second.Name)

			_, err := imgReconcile(ctx, k8sClient, first)
			Expect(err).To(MatchError(ContainSubstring("already patched")))
			_, err = imgReconcile(ctx, k8sClient, second)
			Expect(err).NotTo(HaveOccurred())
			imgRefresh(ctx, workload)
			Expect(mountedAgentName(imgPodSpec(workload))).To(Equal(second.Name))
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			imgExpectAgent(imgPodSpec(workload).Containers[1])
			version := workload.GetResourceVersion()

			imgDeleteAgent(ctx, first)
			imgRefresh(ctx, workload)
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		imgBothWorkloads("second"),
	)

	DescribeTable("removes the agent on CR deletion before another agent takes the workload",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			first := imgStartAgent(ctx, name, wt, "app")
			second := imgCreateAgent(ctx, name+"-second", name, wt, "app")
			imgSetOwner(ctx, workload, second.Name)

			imgDeleteAgent(ctx, first)
			imgRefresh(ctx, workload)
			imgExpectNoAgent(imgPodSpec(workload).Containers[0])
			Expect(imgPodSpec(workload).Volumes).To(BeEmpty())

			_, err := imgReconcile(ctx, k8sClient, second)
			Expect(err).NotTo(HaveOccurred())
			imgRefresh(ctx, workload)
			Expect(mountedAgentName(imgPodSpec(workload))).To(Equal(second.Name))
			imgExpectAgent(imgPodSpec(workload).Containers[0])
		},
		imgBothWorkloads("second-late"),
	)

	DescribeTable("lets another agent use a workload whose agent does not select it anymore",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			imgCreate(ctx, workload)
			takeOver := func(agent *agentsv1beta.LightrunJavaAgent) {
				GinkgoHelper()
				_, err := imgReconcile(ctx, k8sClient, agent)
				Expect(err).NotTo(HaveOccurred())
				imgRefresh(ctx, workload)
				Expect(workload.GetAnnotations()).To(HaveKeyWithValue(annotationAgentName, agent.Name))
				Expect(mountedAgentName(imgPodSpec(workload))).To(Equal(agent.Name))
				imgExpectAgent(imgPodSpec(workload).Containers[0])
			}

			By("the agent moved to another workload")
			moved := imgStartAgent(ctx, name, wt, "app")
			imgRefresh(ctx, moved)
			moved.Spec.WorkloadName = name + "-other"
			Expect(k8sClient.Update(ctx, moved)).To(Succeed())
			removed := imgCreateAgent(ctx, name+"-second", name, wt, "app")
			takeOver(removed)

			By("the agent was removed without cleanup")
			imgRefresh(ctx, removed)
			removed.Finalizers = nil
			Expect(k8sClient.Update(ctx, removed)).To(Succeed())
			Expect(k8sClient.Delete(ctx, removed)).To(Succeed())
			takeOver(imgCreateAgent(ctx, name+"-third", name, wt, "app"))
		},
		imgBothWorkloads("moved"),
	)

	DescribeTable("lets another agent use the workload after CR deletion when the user also owns our annotation",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(name, wt)
			workload.SetAnnotations(map[string]string{annotationAgentName: name})
			imgCreate(ctx, workload)
			imgDeleteAgent(ctx, imgStartAgent(ctx, name, wt, "app"))

			_, err := imgReconcile(ctx, k8sClient, imgCreateAgent(ctx, name+"-next", name, wt, "app"))
			Expect(err).NotTo(HaveOccurred())
		},
		imgBothWorkloads("annotation"),
	)

	It("sends only the changed container fields in a workload patch", func() {
		workload := imgWorkload("img-patch-body", agentsv1beta.WorkloadTypeDeployment)
		workload.SetResourceVersion("1")
		patch := optimisticMergeFrom(workload)
		imgPodSpec(workload).Containers[0].Env = []corev1.EnvVar{{Name: "JAVA_TOOL_OPTIONS", Value: "-agentpath:test"}}

		body, err := patch.Data(workload)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(ContainSubstring("-agentpath:test"))
		Expect(string(body)).NotTo(ContainSubstring(imgAppImage))
	})
})
