package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	agentv1beta "github.com/lightrun-platform/lightrun-k8s-operator/api/v1beta"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	cmNamePrefix                = "lightrunagent-cm-"
	cmVolumeName                = "lightrunagent-config"
	initContainerName           = "lightrun-installer"
	sharedVolumeInitMountPath   = "/tmp/"
	annotationPatchedEnvName    = "lightrun.com/patched-env-name"
	annotationPatchedEnvValue   = "lightrun.com/patched-env-value"
	annotationPatchedContainers = "lightrun.com/patched-containers"
	annotationConfigMapHash     = "lightrun.com/configmap-hash"
	annotationAgentName         = "lightrun.com/lightrunjavaagent"
)

var errNoMatchingContainer = errors.New("none of the containers in containerSelector exist in the workload, update containerSelector if a container was renamed")

func (r *LightrunJavaAgentReconciler) createAgentConfig(lightrunJavaAgent *agentv1beta.LightrunJavaAgent) (corev1.ConfigMap, error) {
	agentMetadata := AgentMetadata{}
	populateTags(lightrunJavaAgent.Spec.AgentTags, lightrunJavaAgent.Spec.AgentName, &agentMetadata)
	jsonString, err := json.Marshal(agentMetadata)
	if err != nil {
		return corev1.ConfigMap{}, err
	}
	configMap := corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: corev1.SchemeGroupVersion.String(), Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      (cmNamePrefix + lightrunJavaAgent.Name),
			Namespace: lightrunJavaAgent.Namespace,
		},
		Data: map[string]string{
			"config":   parseAgentConfig(lightrunJavaAgent.Spec.AgentConfig),
			"metadata": string(jsonString),
		},
	}

	if err := ctrl.SetControllerReference(lightrunJavaAgent, &configMap, r.Scheme); err != nil {
		return configMap, err
	}
	return configMap, nil
}

func (r *LightrunJavaAgentReconciler) patchDeployment(lightrunJavaAgent *agentv1beta.LightrunJavaAgent, secret *corev1.Secret, origDeployment *appsv1.Deployment, deploymentApplyConfig *appsv1ac.DeploymentApplyConfiguration, cmDataHash uint64) error {
	// init spec.template.spec
	deploymentApplyConfig.WithSpec(
		appsv1ac.DeploymentSpec().WithTemplate(
			corev1ac.PodTemplateSpec().WithSpec(
				corev1ac.PodSpec(),
			).WithAnnotations(map[string]string{
				annotationConfigMapHash: fmt.Sprint(cmDataHash),
			}),
		),
	).WithAnnotations(map[string]string{
		annotationAgentName: lightrunJavaAgent.Name,
	})
	r.addVolume(deploymentApplyConfig, lightrunJavaAgent)
	r.addInitContainer(deploymentApplyConfig, lightrunJavaAgent, secret)
	if !hasSelectedContainer(&origDeployment.Spec.Template.Spec, lightrunJavaAgent.Spec.ContainerSelector) {
		return errNoMatchingContainer
	}
	return nil
}

func (r *LightrunJavaAgentReconciler) addVolume(deploymentApplyConfig *appsv1ac.DeploymentApplyConfiguration, lightrunJavaAgent *agentv1beta.LightrunJavaAgent) {
	// Start with base volumes
	volumes := []*corev1ac.VolumeApplyConfiguration{
		corev1ac.Volume().
			WithName(lightrunJavaAgent.Spec.InitContainer.SharedVolumeName).
			WithEmptyDir(
				corev1ac.EmptyDirVolumeSource(),
			),
		corev1ac.Volume().
			WithName(cmVolumeName).
			WithConfigMap(
				corev1ac.ConfigMapVolumeSource().
					WithName(cmNamePrefix+lightrunJavaAgent.Name).
					WithItems(
						corev1ac.KeyToPath().WithKey("config").WithPath("agent.config"),
						corev1ac.KeyToPath().WithKey("metadata").WithPath("agent.metadata.json"),
					),
			),
	}

	// Add secret volume if UseSecretsAsMountedFiles is true
	if lightrunJavaAgent.Spec.UseSecretsAsMountedFiles {
		volumes = append(volumes,
			corev1ac.Volume().WithName("lightrun-secret").
				WithSecret(corev1ac.SecretVolumeSource().
					WithSecretName(lightrunJavaAgent.Spec.SecretName).
					WithItems(
						corev1ac.KeyToPath().WithKey("lightrun_key").WithPath("lightrun_key"),
						corev1ac.KeyToPath().WithKey("pinned_cert_hash").WithPath("pinned_cert_hash"),
					).
					WithDefaultMode(0440)),
		)
	}

	deploymentApplyConfig.Spec.Template.Spec.WithVolumes(volumes...)
}

func (r *LightrunJavaAgentReconciler) addInitContainer(deploymentApplyConfig *appsv1ac.DeploymentApplyConfiguration, lightrunJavaAgent *agentv1beta.LightrunJavaAgent, secret *corev1.Secret) {
	spec := lightrunJavaAgent.Spec
	isImagePullPolicyConfigured := spec.InitContainer.ImagePullPolicy != ""

	// Always mount shared and config volumes
	volumeMounts := []*corev1ac.VolumeMountApplyConfiguration{
		corev1ac.VolumeMount().WithName(spec.InitContainer.SharedVolumeName).WithMountPath(sharedVolumeInitMountPath),
		corev1ac.VolumeMount().WithName(cmVolumeName).WithMountPath("/tmp/cm/"),
	}
	// If using mounted files, mount the secret as a volume
	if spec.UseSecretsAsMountedFiles {
		volumeMounts = append(volumeMounts,
			corev1ac.VolumeMount().WithName("lightrun-secret").WithMountPath("/etc/lightrun/secret").WithReadOnly(true),
		)
	}

	// Always set LIGHTRUN_SERVER
	envVars := []*corev1ac.EnvVarApplyConfiguration{
		corev1ac.EnvVar().WithName("LIGHTRUN_SERVER").WithValue(spec.ServerHostname),
	}
	// If not using mounted files, set LIGHTRUN_KEY and PINNED_CERT from secret as env vars
	if !spec.UseSecretsAsMountedFiles {
		envVars = append(envVars,
			corev1ac.EnvVar().WithName("LIGHTRUN_KEY").WithValueFrom(
				corev1ac.EnvVarSource().WithSecretKeyRef(
					corev1ac.SecretKeySelector().WithName(secret.Name).WithKey("lightrun_key"),
				),
			),
			corev1ac.EnvVar().WithName("PINNED_CERT").WithValueFrom(
				corev1ac.EnvVarSource().WithSecretKeyRef(
					corev1ac.SecretKeySelector().WithName(secret.Name).WithKey("pinned_cert_hash"),
				),
			),
		)
	}

	initContainer := corev1ac.Container().
		WithName(initContainerName).
		WithImage(spec.InitContainer.Image).
		WithVolumeMounts(volumeMounts...).
		WithEnv(envVars...).
		WithSecurityContext(
			corev1ac.SecurityContext().
				WithCapabilities(
					corev1ac.Capabilities().WithDrop(corev1.Capability("ALL")),
				).
				WithRunAsNonRoot(true).
				WithAllowPrivilegeEscalation(false).
				WithSeccompProfile(
					corev1ac.SeccompProfile().
						WithType(corev1.SeccompProfileTypeRuntimeDefault),
				),
		).
		WithResources(
			corev1ac.ResourceRequirements().
				WithLimits(
					corev1.ResourceList{
						corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(50), resource.BinarySI),
						corev1.ResourceMemory: *resource.NewScaledQuantity(int64(64), resource.Scale(6)), // 64M
					},
				).WithRequests(
				corev1.ResourceList{
					corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(50), resource.BinarySI),
					corev1.ResourceMemory: *resource.NewScaledQuantity(int64(64), resource.Scale(6)),
				},
			),
		)
	if isImagePullPolicyConfigured {
		initContainer.WithImagePullPolicy(spec.InitContainer.ImagePullPolicy)
	}
	deploymentApplyConfig.Spec.Template.Spec.WithInitContainers(initContainer)
}

// Client side patch, as we can't update value from 2 sources
func (r *LightrunJavaAgentReconciler) patchJavaToolEnv(deplAnnotations map[string]string, container *corev1.Container, targetEnvVar string, agentArg string) error {
	// Check if some env was already patched before
	patchedEnv := deplAnnotations[annotationPatchedEnvName]
	patchedEnvValue := deplAnnotations[annotationPatchedEnvValue]

	if patchedEnv != targetEnvVar || patchedEnvValue != agentArg {
		// If different env was patched before - unpatch it
		r.unpatchJavaToolEnv(deplAnnotations, container)
	}

	targetEnvVarIndex := findEnvVarIndex(targetEnvVar, container.Env)
	if targetEnvVarIndex == -1 {
		// No such env - add new
		container.Env = append(container.Env, corev1.EnvVar{
			Name:  targetEnvVar,
			Value: agentArg,
		})
	} else {
		if !strings.Contains(container.Env[targetEnvVarIndex].Value, agentArg) {
			container.Env[targetEnvVarIndex].Value = container.Env[targetEnvVarIndex].Value + " " + agentArg
			if len(container.Env[targetEnvVarIndex].Value) > 1024 {
				return errors.New(targetEnvVar + " has more that 1024 chars. This is a limitation of Java")
			}
		}
	}
	return nil
}

func (r *LightrunJavaAgentReconciler) unpatchJavaToolEnv(deplAnnotations map[string]string, container *corev1.Container) {
	patchedEnv := deplAnnotations[annotationPatchedEnvName]
	patchedEnvValue := deplAnnotations[annotationPatchedEnvValue]
	if patchedEnv == "" && patchedEnvValue == "" {
		return
	}

	envVarIndex := findEnvVarIndex(patchedEnv, container.Env)
	if envVarIndex != -1 {
		value := strings.ReplaceAll(container.Env[envVarIndex].Value, patchedEnvValue, "")
		value = strings.TrimSpace(value)
		if value == "" {
			container.Env = slices.Delete(container.Env, envVarIndex, envVarIndex+1)
		} else {
			container.Env[envVarIndex].Value = value
		}
	}
}

func hasSelectedContainer(podSpec *corev1.PodSpec, selector []string) bool {
	return slices.ContainsFunc(podSpec.Containers, func(c corev1.Container) bool { return containsString(selector, c.Name) })
}

// checkMountPath fails if a selected container already mounts another volume at our path. Call it after unpatchContainers, so that a mount left at our path is the user's.
func checkMountPath(podSpec *corev1.PodSpec, selector []string, initContainer agentv1beta.InitContainer) error {
	for _, container := range podSpec.Containers {
		if !containsString(selector, container.Name) {
			continue
		}
		for _, mount := range container.VolumeMounts {
			if mount.MountPath == initContainer.SharedVolumeMountPath && mount.Name != initContainer.SharedVolumeName {
				return fmt.Errorf("container %q already mounts volume %q at %s, set a different sharedVolumeMountPath", container.Name, mount.Name, mount.MountPath)
			}
		}
	}
	return nil
}

// Client side patch. If we apply any field of an app container, the API server keeps that container after its owner renames it, but without an image.
func addVolumeMount(container *corev1.Container, name string, mountPath string) {
	for i := range container.VolumeMounts {
		if container.VolumeMounts[i].MountPath == mountPath {
			container.VolumeMounts[i].Name = name
			return
		}
	}
	container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: name, MountPath: mountPath})
}

// unpatchContainers removes the agent from the containers we patched, except the selected ones whose mount is still correct. It reports whether anything changed.
// The env var and the mount must go in one patch, before the volume is removed. The JVM does not start if -agentpath points to a missing file.
func (r *LightrunJavaAgentReconciler) unpatchContainers(annotations map[string]string, podSpec *corev1.PodSpec, selector []string, initContainer agentv1beta.InitContainer) bool {
	before := podSpec.DeepCopy()
	patchedContainers := strings.Split(annotations[annotationPatchedContainers], ",")
	patchedVolumeName := patchedSharedVolumeName(podSpec, initContainer.SharedVolumeName)
	for i := range podSpec.Containers {
		container := &podSpec.Containers[i]
		if !containsString(patchedContainers, container.Name) {
			continue
		}
		if containsString(selector, container.Name) && slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == initContainer.SharedVolumeName && m.MountPath == initContainer.SharedVolumeMountPath
		}) {
			continue
		}
		r.unpatchJavaToolEnv(annotations, container)
		// The user can mount a volume with the same name at another path, so match our mount path too.
		// The annotation has the path of the last patch. It is missing if an older version added the mount but failed to add the env var, so check the path in the CR as well.
		container.VolumeMounts = slices.DeleteFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == patchedVolumeName &&
				(m.MountPath == initContainer.SharedVolumeMountPath || strings.HasPrefix(annotations[annotationPatchedEnvValue], "-agentpath:"+m.MountPath+"/agent/"))
		})
	}
	return !equality.Semantic.DeepEqual(before, podSpec)
}

// patchedSharedVolumeName returns the volume name of the last apply, which can differ from the one in the CR now
func patchedSharedVolumeName(podSpec *corev1.PodSpec, fallback string) string {
	for _, container := range podSpec.InitContainers {
		if container.Name != initContainerName {
			continue
		}
		for _, mount := range container.VolumeMounts {
			if mount.MountPath == sharedVolumeInitMountPath {
				return mount.Name
			}
		}
	}
	return fallback
}

// patchStatefulSet applies changes to a StatefulSet to inject the Lightrun agent
func (r *LightrunJavaAgentReconciler) patchStatefulSet(lightrunJavaAgent *agentv1beta.LightrunJavaAgent, secret *corev1.Secret, origStatefulSet *appsv1.StatefulSet, statefulSetApplyConfig *appsv1ac.StatefulSetApplyConfiguration, cmDataHash uint64) error {
	// init spec.template.spec
	statefulSetApplyConfig.WithSpec(
		appsv1ac.StatefulSetSpec().WithTemplate(
			corev1ac.PodTemplateSpec().WithSpec(
				corev1ac.PodSpec(),
			).WithAnnotations(map[string]string{
				annotationConfigMapHash: fmt.Sprint(cmDataHash),
			}),
		),
	).WithAnnotations(map[string]string{
		annotationAgentName: lightrunJavaAgent.Name,
	})

	// Add volumes to the StatefulSet
	r.addVolumeToStatefulSet(statefulSetApplyConfig, lightrunJavaAgent)
	// Add init container to the StatefulSet
	r.addInitContainerToStatefulSet(statefulSetApplyConfig, lightrunJavaAgent, secret)
	if !hasSelectedContainer(&origStatefulSet.Spec.Template.Spec, lightrunJavaAgent.Spec.ContainerSelector) {
		return errNoMatchingContainer
	}
	return nil
}

func (r *LightrunJavaAgentReconciler) addVolumeToStatefulSet(statefulSetApplyConfig *appsv1ac.StatefulSetApplyConfiguration, lightrunJavaAgent *agentv1beta.LightrunJavaAgent) {
	// Start with base volumes
	volumes := []*corev1ac.VolumeApplyConfiguration{
		corev1ac.Volume().
			WithName(lightrunJavaAgent.Spec.InitContainer.SharedVolumeName).
			WithEmptyDir(
				corev1ac.EmptyDirVolumeSource(),
			),
		corev1ac.Volume().
			WithName(cmVolumeName).
			WithConfigMap(
				corev1ac.ConfigMapVolumeSource().
					WithName(cmNamePrefix+lightrunJavaAgent.Name).
					WithItems(
						corev1ac.KeyToPath().WithKey("config").WithPath("agent.config"),
						corev1ac.KeyToPath().WithKey("metadata").WithPath("agent.metadata.json"),
					),
			),
	}

	// Add secret volume if UseSecretsAsMountedFiles is true
	if lightrunJavaAgent.Spec.UseSecretsAsMountedFiles {
		volumes = append(volumes,
			corev1ac.Volume().WithName("lightrun-secret").
				WithSecret(corev1ac.SecretVolumeSource().
					WithSecretName(lightrunJavaAgent.Spec.SecretName).
					WithItems(
						corev1ac.KeyToPath().WithKey("lightrun_key").WithPath("lightrun_key"),
						corev1ac.KeyToPath().WithKey("pinned_cert_hash").WithPath("pinned_cert_hash"),
					).
					WithDefaultMode(0440)),
		)
	}

	statefulSetApplyConfig.Spec.Template.Spec.WithVolumes(volumes...)
}

func (r *LightrunJavaAgentReconciler) addInitContainerToStatefulSet(statefulSetApplyConfig *appsv1ac.StatefulSetApplyConfiguration, lightrunJavaAgent *agentv1beta.LightrunJavaAgent, secret *corev1.Secret) {
	spec := lightrunJavaAgent.Spec
	isImagePullPolicyConfigured := spec.InitContainer.ImagePullPolicy != ""

	// Always mount shared and config volumes
	volumeMounts := []*corev1ac.VolumeMountApplyConfiguration{
		corev1ac.VolumeMount().WithName(spec.InitContainer.SharedVolumeName).WithMountPath(sharedVolumeInitMountPath),
		corev1ac.VolumeMount().WithName(cmVolumeName).WithMountPath("/tmp/cm/"),
	}
	// If using mounted files, mount the secret as a volume
	if spec.UseSecretsAsMountedFiles {
		volumeMounts = append(volumeMounts,
			corev1ac.VolumeMount().WithName("lightrun-secret").WithMountPath("/etc/lightrun/secret").WithReadOnly(true),
		)
	}

	// Always set LIGHTRUN_SERVER
	envVars := []*corev1ac.EnvVarApplyConfiguration{
		corev1ac.EnvVar().WithName("LIGHTRUN_SERVER").WithValue(spec.ServerHostname),
	}
	// If not using mounted files, set LIGHTRUN_KEY and PINNED_CERT from secret as env vars
	if !spec.UseSecretsAsMountedFiles {
		envVars = append(envVars,
			corev1ac.EnvVar().WithName("LIGHTRUN_KEY").WithValueFrom(
				corev1ac.EnvVarSource().WithSecretKeyRef(
					corev1ac.SecretKeySelector().WithName(secret.Name).WithKey("lightrun_key"),
				),
			),
			corev1ac.EnvVar().WithName("PINNED_CERT").WithValueFrom(
				corev1ac.EnvVarSource().WithSecretKeyRef(
					corev1ac.SecretKeySelector().WithName(secret.Name).WithKey("pinned_cert_hash"),
				),
			),
		)
	}

	initContainer := corev1ac.Container().
		WithName(initContainerName).
		WithImage(spec.InitContainer.Image).
		WithVolumeMounts(volumeMounts...).
		WithEnv(envVars...).
		WithSecurityContext(
			corev1ac.SecurityContext().
				WithCapabilities(
					corev1ac.Capabilities().WithDrop(corev1.Capability("ALL")),
				).
				WithRunAsNonRoot(true).
				WithAllowPrivilegeEscalation(false).
				WithSeccompProfile(
					corev1ac.SeccompProfile().
						WithType(corev1.SeccompProfileTypeRuntimeDefault),
				),
		).
		WithResources(
			corev1ac.ResourceRequirements().
				WithLimits(
					corev1.ResourceList{
						corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(50), resource.BinarySI),
						corev1.ResourceMemory: *resource.NewScaledQuantity(int64(64), resource.Scale(6)), // 64M
					},
				).WithRequests(
				corev1.ResourceList{
					corev1.ResourceCPU:    *resource.NewMilliQuantity(int64(50), resource.BinarySI),
					corev1.ResourceMemory: *resource.NewScaledQuantity(int64(64), resource.Scale(6)),
				},
			),
		)
	if isImagePullPolicyConfigured {
		initContainer.WithImagePullPolicy(spec.InitContainer.ImagePullPolicy)
	}
	statefulSetApplyConfig.Spec.Template.Spec.WithInitContainers(initContainer)
}

// configMapDataHash calculates a hash of the ConfigMap data to detect changes
func configMapDataHash(cmData map[string]string) uint64 {
	keys := make([]string, 0, len(cmData))
	for k := range cmData {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var hashString string
	for _, k := range keys {
		hashString += cmData[k]
	}
	return hash(hashString)
}
