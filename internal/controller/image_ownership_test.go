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
})
