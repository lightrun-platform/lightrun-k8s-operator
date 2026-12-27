package controller

import (
	"context"
	"encoding/json"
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
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	imgTimeout    = 20 * time.Second
	imgInterval   = 250 * time.Millisecond
	imgSecretName = "image-ownership-secret"
	imgAppImage   = "busybox:1.36"
	imgStaleImage = "busybox:stale"
	imgDeplOwner  = "lightrun-conrtoller"
	imgStsOwner   = "lightrun-controller"
)

func imgPodTemplate(name string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", Image: imgAppImage}},
		},
	}
}

func imgAgent(name, workload string, wt agentsv1beta.WorkloadType) *agentsv1beta.LightrunJavaAgent {
	return &agentsv1beta.LightrunJavaAgent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: agentsv1beta.LightrunJavaAgentSpec{
			WorkloadName:      workload,
			WorkloadType:      wt,
			SecretName:        imgSecretName,
			ServerHostname:    "example.lightrun.com",
			AgentName:         "image-ownership-agent",
			AgentTags:         []string{"image-ownership"},
			AgentEnvVarName:   "JAVA_TOOL_OPTIONS",
			ContainerSelector: []string{"app"},
			InitContainer: agentsv1beta.InitContainer{
				Image:                 "lightruncom/lightrun-init-agent:latest",
				SharedVolumeName:      "lightrun-agent-init",
				SharedVolumeMountPath: "/lightrun",
			},
		},
	}
}

func imgDeployment(name, namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: imgPodTemplate(name),
		},
	}
}

func imgStatefulSet(name, namespace string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: appsv1.StatefulSetSpec{
			ServiceName: name,
			Selector:    &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template:    imgPodTemplate(name),
		},
	}
}

func imgCreate(ctx context.Context, obj client.Object) {
	GinkgoHelper()
	Expect(k8sClient.Create(ctx, obj)).To(Succeed())
	DeferCleanup(func(ctx context.Context) {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj))
		}, imgTimeout, imgInterval).Should(BeTrue())
	})
}

func imgLegacyApply(ctx context.Context, applyConfig interface{}, owner string) {
	GinkgoHelper()
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(applyConfig)
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Patch(ctx, &unstructured.Unstructured{Object: obj}, client.Apply,
		client.FieldOwner(owner), client.ForceOwnership)).To(Succeed())
}

func imgLegacyTemplate(image string) *corev1ac.PodTemplateSpecApplyConfiguration {
	return corev1ac.PodTemplateSpec().WithSpec(corev1ac.PodSpec().WithContainers(
		corev1ac.Container().WithName("app").WithImage(image)))
}

func imgLegacyDeployment(name, namespace, image string) *appsv1ac.DeploymentApplyConfiguration {
	return appsv1ac.Deployment(name, namespace).WithSpec(appsv1ac.DeploymentSpec().WithTemplate(imgLegacyTemplate(image)))
}

func imgLegacyStatefulSet(name, namespace, image string) *appsv1ac.StatefulSetApplyConfiguration {
	return appsv1ac.StatefulSet(name, namespace).WithSpec(appsv1ac.StatefulSetSpec().WithTemplate(imgLegacyTemplate(image)))
}

func imgWorkloadImage(workload client.Object) string {
	GinkgoHelper()
	switch w := workload.(type) {
	case *appsv1.Deployment:
		return w.Spec.Template.Spec.Containers[0].Image
	case *appsv1.StatefulSet:
		return w.Spec.Template.Spec.Containers[0].Image
	}
	Fail("unsupported workload type")
	return ""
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

func imgWorkload(wt agentsv1beta.WorkloadType, name string) client.Object {
	if wt == agentsv1beta.WorkloadTypeStatefulSet {
		return imgStatefulSet(name, metav1.NamespaceDefault)
	}
	return imgDeployment(name, metav1.NamespaceDefault)
}

func imgPodSpec(workload client.Object) *corev1.PodSpec {
	GinkgoHelper()
	switch w := workload.(type) {
	case *appsv1.Deployment:
		return &w.Spec.Template.Spec
	case *appsv1.StatefulSet:
		return &w.Spec.Template.Spec
	}
	Fail("unsupported workload type")
	return nil
}

func imgUserApply(ctx context.Context, workload client.Object, containerName string) error {
	obj := workload.DeepCopyObject().(client.Object)
	kind := "Deployment"
	if _, ok := obj.(*appsv1.StatefulSet); ok {
		kind = "StatefulSet"
	}
	imgPodSpec(obj).Containers[0].Name = containerName
	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: fields}
	u.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind(kind))
	unstructured.RemoveNestedField(u.Object, "status")
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "spec", "template", "metadata", "creationTimestamp")
	return k8sClient.Patch(ctx, u, client.Apply, client.FieldOwner("gitops"), client.ForceOwnership)
}

func imgContainers(ctx context.Context, workload client.Object) map[string]string {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
	images := map[string]string{}
	for _, c := range imgPodSpec(workload).Containers {
		images[c.Name] = c.Image
	}
	return images
}

func imgReconcile(ctx context.Context, c client.Client, agent client.Object) (ctrl.Result, error) {
	reconciler := &LightrunJavaAgentReconciler{Client: c, Scheme: k8sClient.Scheme(), Log: logger}
	return reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)})
}

func imgFinishDeletion(ctx context.Context, agent client.Object) {
	GinkgoHelper()
	Eventually(func() error {
		_, err := imgReconcile(ctx, k8sClient, agent)
		return err
	}, imgTimeout, imgInterval).Should(Succeed())
	Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent))).To(BeTrue())
}

func imgRenameStatefulSetContainer(ctx context.Context, workload, desired client.Object) {
	GinkgoHelper()
	err := imgUserApply(ctx, desired, "renamed")
	if apierrors.IsInvalid(err) {
		Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
		Skip("this Kubernetes version rejects StatefulSet containers without an image")
	}
	Expect(err).NotTo(HaveOccurred())
	Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": "", "renamed": imgAppImage}))
}

func imgStartAgent(ctx context.Context, name string, wt agentsv1beta.WorkloadType, selector ...string) *agentsv1beta.LightrunJavaAgent {
	GinkgoHelper()
	s := corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: imgSecretName, Namespace: metav1.NamespaceDefault},
		StringData: map[string]string{"lightrun_key": "k", "pinned_cert_hash": "h"},
	}
	Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &s))).To(Succeed())
	agent := imgAgent(name, name, wt)
	agent.Namespace = metav1.NamespaceDefault
	agent.Spec.ContainerSelector = selector
	Expect(k8sClient.Create(ctx, agent)).To(Succeed())
	DeferCleanup(func(ctx context.Context) {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, agent))).To(Succeed())
		imgFinishDeletion(ctx, agent)
	})
	_, err := imgReconcile(ctx, k8sClient, agent)
	Expect(err).NotTo(HaveOccurred())
	return agent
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

func imgSelect(ctx context.Context, agent *agentsv1beta.LightrunJavaAgent, selector ...string) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
	agent.Spec.ContainerSelector = selector
	Expect(k8sClient.Update(ctx, agent)).To(Succeed())
}

func imgExpectDetached(ctx context.Context, workload client.Object) {
	GinkgoHelper()
	imgContainers(ctx, workload)
	spec := imgPodSpec(workload)
	Expect(spec.InitContainers).To(BeEmpty())
	Expect(spec.Volumes).To(BeEmpty())
	for _, c := range spec.Containers {
		Expect(c.VolumeMounts).To(BeEmpty())
		Expect(c.Env).To(BeEmpty())
	}
	for _, annotation := range []string{annotationAgentName, annotationPatchedEnvName, annotationPatchedEnvValue} {
		Expect(workload.GetAnnotations()).NotTo(HaveKey(annotation))
	}
}

func imgOwners(managedFields []metav1.ManagedFieldsEntry) []string {
	owners := []string{}
	for _, mf := range managedFields {
		if mf.FieldsV1 == nil {
			continue
		}
		var fields map[string]interface{}
		Expect(json.Unmarshal(mf.FieldsV1.Raw, &fields)).To(Succeed())
		_, found, err := unstructured.NestedFieldNoCopy(fields, "f:spec", "f:template", "f:spec", "f:containers", `k:{"name":"app"}`, "f:image")
		Expect(err).NotTo(HaveOccurred())
		if found {
			owners = append(owners, mf.Manager)
		}
	}
	return owners
}

func imgAppContainerFields(managedFields []metav1.ManagedFieldsEntry, manager string) map[string]interface{} {
	for _, mf := range managedFields {
		if mf.Manager != manager || mf.Operation != metav1.ManagedFieldsOperationApply || mf.FieldsV1 == nil {
			continue
		}
		var fields map[string]interface{}
		Expect(json.Unmarshal(mf.FieldsV1.Raw, &fields)).To(Succeed())
		app, found, err := unstructured.NestedMap(fields, "f:spec", "f:template", "f:spec", "f:containers", `k:{"name":"app"}`)
		Expect(err).NotTo(HaveOccurred())
		if found {
			return app
		}
	}
	return nil
}

func imgIsPatched(spec corev1.PodSpec) bool {
	for _, c := range spec.InitContainers {
		if c.Name == initContainerName {
			return true
		}
	}
	return false
}

var _ = Describe("Application container image ownership", func() {
	ctx := context.Background()

	BeforeEach(func() {
		ns := corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace}}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &ns))).To(Succeed())
		s := corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: imgSecretName, Namespace: testNamespace},
			StringData: map[string]string{"lightrun_key": "k", "pinned_cert_hash": "h"},
		}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &s))).To(Succeed())
	})

	It("does not take ownership of the Deployment container image", func() {
		key := types.NamespacedName{Name: "img-depl", Namespace: testNamespace}
		imgCreate(ctx, imgDeployment(key.Name, key.Namespace))
		imgCreate(ctx, imgAgent("img-depl-agent", key.Name, agentsv1beta.WorkloadTypeDeployment))

		var d appsv1.Deployment
		Eventually(func() bool {
			return k8sClient.Get(ctx, key, &d) == nil && imgIsPatched(d.Spec.Template.Spec)
		}, imgTimeout, imgInterval).Should(BeTrue())

		app := imgAppContainerFields(d.ManagedFields, imgDeplOwner)
		Expect(app).To(HaveKey("f:volumeMounts"))
		Expect(app).NotTo(HaveKey("f:image"))
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(imgAppImage))
	})

	It("does not take ownership of the StatefulSet container image", func() {
		key := types.NamespacedName{Name: "img-sts", Namespace: testNamespace}
		imgCreate(ctx, imgStatefulSet(key.Name, key.Namespace))
		imgCreate(ctx, imgAgent("img-sts-agent", key.Name, agentsv1beta.WorkloadTypeStatefulSet))

		var s appsv1.StatefulSet
		Eventually(func() bool {
			return k8sClient.Get(ctx, key, &s) == nil && imgIsPatched(s.Spec.Template.Spec)
		}, imgTimeout, imgInterval).Should(BeTrue())

		app := imgAppContainerFields(s.ManagedFields, imgStsOwner)
		Expect(app).To(HaveKey("f:volumeMounts"))
		Expect(app).NotTo(HaveKey("f:image"))
		Expect(s.Spec.Template.Spec.Containers[0].Image).To(Equal(imgAppImage))
	})

	It("releases the image owned by an older operator version and keeps the value", func() {
		key := types.NamespacedName{Name: "img-legacy", Namespace: testNamespace}
		imgCreate(ctx, imgDeployment(key.Name, key.Namespace))

		imgLegacyApply(ctx, imgLegacyDeployment(key.Name, key.Namespace, imgAppImage), imgDeplOwner)

		var d appsv1.Deployment
		Expect(k8sClient.Get(ctx, key, &d)).To(Succeed())
		Expect(imgAppContainerFields(d.ManagedFields, imgDeplOwner)).To(HaveKey("f:image"))

		imgCreate(ctx, imgAgent("img-legacy-agent", key.Name, agentsv1beta.WorkloadTypeDeployment))
		Eventually(func() bool {
			return k8sClient.Get(ctx, key, &d) == nil && imgIsPatched(d.Spec.Template.Spec)
		}, imgTimeout, imgInterval).Should(BeTrue())

		Expect(imgAppContainerFields(d.ManagedFields, imgDeplOwner)).NotTo(HaveKey("f:image"))
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(imgAppImage))

		Expect(k8sClient.Delete(ctx, imgAgent("img-legacy-agent", key.Name, agentsv1beta.WorkloadTypeDeployment))).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: "img-legacy-agent", Namespace: testNamespace}, &agentsv1beta.LightrunJavaAgent{}))
		}, imgTimeout, imgInterval).Should(BeTrue())
		Expect(k8sClient.Get(ctx, key, &d)).To(Succeed())
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(imgAppImage))
	})

	It("releases the Deployment image when an older operator version is its only owner", func() {
		key := types.NamespacedName{Name: "img-sole", Namespace: testNamespace}
		imgCreate(ctx, imgDeployment(key.Name, key.Namespace))
		imgLegacyApply(ctx, imgLegacyDeployment(key.Name, key.Namespace, imgStaleImage), imgDeplOwner)

		var d appsv1.Deployment
		Expect(k8sClient.Get(ctx, key, &d)).To(Succeed())
		Expect(imgOwners(d.ManagedFields)).To(ConsistOf(imgDeplOwner))

		imgCreate(ctx, imgAgent("img-sole-agent", key.Name, agentsv1beta.WorkloadTypeDeployment))
		Eventually(func() bool {
			return k8sClient.Get(ctx, key, &d) == nil && imgIsPatched(d.Spec.Template.Spec)
		}, imgTimeout, imgInterval).Should(BeTrue())

		Expect(imgOwners(d.ManagedFields)).To(BeEmpty())
		Expect(imgAppContainerFields(d.ManagedFields, imgDeplOwner)).To(HaveKey("f:volumeMounts"))
		Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal(imgStaleImage))
	})

	It("releases the StatefulSet image when an older operator version is its only owner", func() {
		key := types.NamespacedName{Name: "img-sole-sts", Namespace: testNamespace}
		imgCreate(ctx, imgStatefulSet(key.Name, key.Namespace))
		imgLegacyApply(ctx, imgLegacyStatefulSet(key.Name, key.Namespace, imgStaleImage), imgStsOwner)

		var s appsv1.StatefulSet
		Expect(k8sClient.Get(ctx, key, &s)).To(Succeed())
		Expect(imgOwners(s.ManagedFields)).To(ConsistOf(imgStsOwner))

		imgCreate(ctx, imgAgent("img-sole-sts-agent", key.Name, agentsv1beta.WorkloadTypeStatefulSet))
		Eventually(func() bool {
			return k8sClient.Get(ctx, key, &s) == nil && imgIsPatched(s.Spec.Template.Spec)
		}, imgTimeout, imgInterval).Should(BeTrue())

		Expect(imgOwners(s.ManagedFields)).To(BeEmpty())
		Expect(imgAppContainerFields(s.ManagedFields, imgStsOwner)).To(HaveKey("f:volumeMounts"))
		Expect(s.Spec.Template.Spec.Containers[0].Image).To(Equal(imgStaleImage))
	})

	DescribeTable("finishes CR deletion when an older operator version is the only owner of the image",
		func(name string, wt agentsv1beta.WorkloadType, workload client.Object, legacy interface{}, owner string) {
			imgCreate(ctx, workload)
			imgLegacyApply(ctx, legacy, owner)

			agent := imgAgent(name, workload.GetName(), wt)
			agent.Namespace = workload.GetNamespace()
			agent.Finalizers = []string{finalizerName}
			Expect(k8sClient.Create(ctx, agent)).To(Succeed())
			Expect(k8sClient.Delete(ctx, agent)).To(Succeed())

			reconciler := &LightrunJavaAgentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Log: logger}
			Eventually(func() error {
				_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)})
				return err
			}, imgTimeout, imgInterval).Should(Succeed())

			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent))).To(BeTrue())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			Expect(imgOwners(workload.GetManagedFields())).To(BeEmpty())
			Expect(imgWorkloadImage(workload)).To(Equal(imgStaleImage))
		},
		Entry("Deployment", "img-del-agent", agentsv1beta.WorkloadTypeDeployment,
			imgDeployment("img-del", metav1.NamespaceDefault), imgLegacyDeployment("img-del", metav1.NamespaceDefault, imgStaleImage), imgDeplOwner),
		Entry("StatefulSet", "img-del-sts-agent", agentsv1beta.WorkloadTypeStatefulSet,
			imgStatefulSet("img-del-sts", metav1.NamespaceDefault), imgLegacyStatefulSet("img-del-sts", metav1.NamespaceDefault, imgStaleImage), imgStsOwner),
	)

	It("removes the old container after a StatefulSet container is renamed with server-side apply", func() {
		wt := agentsv1beta.WorkloadTypeStatefulSet
		workload := imgWorkload(wt, "img-rename-sts")
		desired := workload.DeepCopyObject().(client.Object)
		Expect(imgUserApply(ctx, desired, "app")).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
		agent := imgStartAgent(ctx, workload.GetName(), wt, "app", "renamed")

		imgRenameStatefulSetContainer(ctx, workload, desired)

		_, err := imgReconcile(ctx, k8sClient, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
		renamed := imgPodSpec(workload).Containers[0]
		Expect(renamed.VolumeMounts).To(HaveLen(1))
		Expect(findEnvVarIndex("JAVA_TOOL_OPTIONS", renamed.Env)).NotTo(Equal(-1))
	})

	It("removes the old StatefulSet container when the selector does not match the new name", func() {
		wt := agentsv1beta.WorkloadTypeStatefulSet
		workload := imgWorkload(wt, "img-rename-miss")
		desired := workload.DeepCopyObject().(client.Object)
		Expect(imgUserApply(ctx, desired, "app")).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
		agent := imgStartAgent(ctx, workload.GetName(), wt, "app")

		imgRenameStatefulSetContainer(ctx, workload, desired)
		_, err := imgReconcile(ctx, k8sClient, agent)
		Expect(err).NotTo(HaveOccurred())
		Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
		_, err = imgReconcile(ctx, k8sClient, agent)
		Expect(err).To(MatchError(ContainSubstring("unable to find matching container")))
	})

	It("allows a Deployment container rename after the agent is deleted and recreated", func() {
		wt := agentsv1beta.WorkloadTypeDeployment
		workload := imgWorkload(wt, "img-rename-depl")
		desired := workload.DeepCopyObject().(client.Object)
		Expect(imgUserApply(ctx, desired, "app")).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
		agent := imgStartAgent(ctx, workload.GetName(), wt, "app")

		Expect(apierrors.IsInvalid(imgUserApply(ctx, desired, "renamed"))).To(BeTrue())
		Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))

		Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
		imgFinishDeletion(ctx, agent)
		Expect(imgUserApply(ctx, desired, "renamed")).To(Succeed())
		imgStartAgent(ctx, workload.GetName(), wt, "renamed")
		Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
		Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(HaveLen(1))
	})

	DescribeTable("does not write to the workload from a stale read",
		func(name string, wt agentsv1beta.WorkloadType, change func(*corev1.PodSpec), deleteAgent bool) {
			workload := imgWorkload(wt, name)
			imgCreate(ctx, workload)
			agent := imgAgent(name, name, wt)
			if deleteAgent {
				agent = imgStartAgent(ctx, name, wt, "app")
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			}
			stale := workload.DeepCopyObject().(client.Object)
			change(imgPodSpec(workload))
			Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			want := imgContainers(ctx, workload)

			staleClient := &imgStaleReadClient{Client: k8sClient, stale: stale}
			if deleteAgent {
				Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
			} else {
				s := corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: imgSecretName, Namespace: metav1.NamespaceDefault},
					StringData: map[string]string{"lightrun_key": "k", "pinned_cert_hash": "h"},
				}
				Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &s))).To(Succeed())
				agent.Namespace = metav1.NamespaceDefault
				Expect(k8sClient.Create(ctx, agent)).To(Succeed())
				DeferCleanup(func(ctx context.Context) {
					Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
					imgFinishDeletion(ctx, agent)
				})
			}
			result, err := imgReconcile(ctx, staleClient, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(want))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeTrue())
		},
		Entry("Deployment container rename", "img-stale-depl", agentsv1beta.WorkloadTypeDeployment,
			func(s *corev1.PodSpec) { s.Containers[0].Name = "renamed" }, false),
		Entry("StatefulSet container rename", "img-stale-sts", agentsv1beta.WorkloadTypeStatefulSet,
			func(s *corev1.PodSpec) { s.Containers[0].Name = "renamed" }, false),
		Entry("Deployment image bump during agent deletion", "img-stale-del-depl", agentsv1beta.WorkloadTypeDeployment,
			func(s *corev1.PodSpec) { s.Containers[0].Image = "busybox:new" }, true),
		Entry("StatefulSet image bump during agent deletion", "img-stale-del-sts", agentsv1beta.WorkloadTypeStatefulSet,
			func(s *corev1.PodSpec) { s.Containers[0].Image = "busybox:new" }, true),
	)

	DescribeTable("does not change the workload when it is already patched",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			version := workload.GetResourceVersion()

			result, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeFalse())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		Entry("Deployment", "img-noop-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-noop-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	DescribeTable("allows a container rename after the selector is changed first",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			desired := workload.DeepCopyObject().(client.Object)
			Expect(imgUserApply(ctx, desired, "app")).To(Succeed())
			DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, workload)).To(Succeed()) })
			agent := imgStartAgent(ctx, name, wt, "app")

			imgSelect(ctx, agent, "renamed")
			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(errNoMatchingContainer))
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": imgAppImage}))
			imgExpectDetached(ctx, workload)

			Expect(imgUserApply(ctx, desired, "renamed")).To(Succeed())
			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"renamed": imgAppImage}))
			Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(HaveLen(1))
			Expect(imgPodSpec(workload).Containers[0].Env).To(HaveLen(1))
		},
		Entry("Deployment", "img-select-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-select-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	DescribeTable("does not touch a workload it never patched when no container matches",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			imgPodSpec(workload).Containers[0].Env = []corev1.EnvVar{{Name: "JAVA_TOOL_OPTIONS", Value: "-Dkeep=true"}}
			imgCreate(ctx, workload)
			version := workload.GetResourceVersion()
			agent := imgAgent(name, name, wt)
			agent.Namespace = metav1.NamespaceDefault
			agent.Spec.ContainerSelector = []string{"missing"}
			s := corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: imgSecretName, Namespace: metav1.NamespaceDefault},
				StringData: map[string]string{"lightrun_key": "k", "pinned_cert_hash": "h"},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &s))).To(Succeed())
			Expect(k8sClient.Create(ctx, agent)).To(Succeed())
			DeferCleanup(func(ctx context.Context) {
				Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
				imgFinishDeletion(ctx, agent)
			})

			_, err := imgReconcile(ctx, k8sClient, agent)
			Expect(err).To(MatchError(errNoMatchingContainer))
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		Entry("Deployment", "img-never-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-never-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	DescribeTable("removes the agent env var from a container that is no longer selected",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			spec := imgPodSpec(workload)
			spec.Containers = append(spec.Containers, corev1.Container{Name: "side", Image: imgAppImage})
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app", "side")

			imgSelect(ctx, agent, "side")
			applies := 0
			_, err := imgReconcile(ctx, &imgApplyHookClient{Client: k8sClient, before: func() {
				applies++
				imgContainers(ctx, workload)
				Expect(imgPodSpec(workload).Containers[0].Env).To(BeEmpty())
				Expect(imgPodSpec(workload).Containers[0].VolumeMounts).To(HaveLen(1))
			}}, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(applies).To(Equal(1))
			imgContainers(ctx, workload)
			app, side := imgPodSpec(workload).Containers[0], imgPodSpec(workload).Containers[1]
			Expect(app.VolumeMounts).To(BeEmpty())
			Expect(app.Env).To(BeEmpty())
			Expect(side.VolumeMounts).To(HaveLen(1))
			Expect(side.Env).To(HaveLen(1))
		},
		Entry("Deployment", "img-deselect-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-deselect-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	DescribeTable("keeps an image changed between the apply and the env patch",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			imgCreate(ctx, workload)
			agent := imgStartAgent(ctx, name, wt, "app")
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
			agent.Spec.AgentCliFlags = "--changed"
			Expect(k8sClient.Update(ctx, agent)).To(Succeed())

			result, err := imgReconcile(ctx, &imgApplyHookClient{Client: k8sClient, after: func() {
				imgContainers(ctx, workload)
				imgPodSpec(workload).Containers[0].Image = "busybox:new"
				Expect(k8sClient.Update(ctx, workload)).To(Succeed())
			}}, agent)
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": "busybox:new"}))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Requeue).To(BeTrue())

			_, err = imgReconcile(ctx, k8sClient, agent)
			Expect(err).NotTo(HaveOccurred())
			Expect(imgContainers(ctx, workload)).To(Equal(map[string]string{"app": "busybox:new"}))
			Expect(imgPodSpec(workload).Containers[0].Env[0].Value).To(HaveSuffix("--changed"))
		},
		Entry("Deployment", "img-race-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-race-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	DescribeTable("leaves the workload alone when the deleted agent no longer owns it",
		func(name string, wt agentsv1beta.WorkloadType) {
			workload := imgWorkload(wt, name)
			imgCreate(ctx, workload)
			first := imgStartAgent(ctx, name, wt, "app")
			imgSelect(ctx, first, "missing")
			_, err := imgReconcile(ctx, k8sClient, first)
			Expect(err).To(MatchError(errNoMatchingContainer))

			second := imgAgent(name+"-second", name, wt)
			second.Namespace = metav1.NamespaceDefault
			Expect(k8sClient.Create(ctx, second)).To(Succeed())
			DeferCleanup(func(ctx context.Context) {
				Expect(k8sClient.Delete(ctx, second)).To(Succeed())
				imgFinishDeletion(ctx, second)
			})
			_, err = imgReconcile(ctx, k8sClient, second)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			Expect(workload.GetAnnotations()).To(HaveKeyWithValue(annotationAgentName, second.Name))
			version := workload.GetResourceVersion()

			Expect(k8sClient.Delete(ctx, first)).To(Succeed())
			_, err = imgReconcile(ctx, k8sClient, first)
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(first), first))).To(BeTrue())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(workload), workload)).To(Succeed())
			Expect(workload.GetResourceVersion()).To(Equal(version))
		},
		Entry("Deployment", "img-owner-depl", agentsv1beta.WorkloadTypeDeployment),
		Entry("StatefulSet", "img-owner-sts", agentsv1beta.WorkloadTypeStatefulSet),
	)

	It("sends only the changed container fields in a workload patch", func() {
		deployment := imgDeployment("img-patch-body", metav1.NamespaceDefault)
		deployment.ResourceVersion = "1"
		patch := optimisticMergeFrom(deployment)
		container := &deployment.Spec.Template.Spec.Containers[0]
		container.Env = append(container.Env, corev1.EnvVar{Name: "JAVA_TOOL_OPTIONS", Value: "-agentpath:test"})

		body, err := patch.Data(deployment)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(ContainSubstring("-agentpath:test"))
		Expect(string(body)).NotTo(ContainSubstring(imgAppImage))
	})
})
