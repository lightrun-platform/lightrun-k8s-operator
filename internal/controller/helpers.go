package controller

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"sort"
	"time"

	agentv1beta "github.com/lightrun-platform/lightrun-k8s-operator/api/v1beta"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	reconcileTypeReady          = "Ready"
	reconcileTypeProgressing    = "ReconcileProgressing"
	reconcileTypeNotProgressing = "ReconcileFailed"
)

func (r *LightrunJavaAgentReconciler) mapDeploymentToAgent(ctx context.Context, obj client.Object) []reconcile.Request {
	deployment := obj.(*appsv1.Deployment)
	var agents agentv1beta.LightrunJavaAgentList
	if err := r.List(ctx, &agents,
		client.InNamespace(deployment.Namespace),
		client.MatchingFields{
			workloadNameIndexField: deployment.Name,
		},
	); err != nil {
		r.Log.Error(err, "failed to list by workloadNameIndexField")
		return nil
	}

	requests := make([]reconcile.Request, len(agents.Items))
	for i, a := range agents.Items {
		requests[i] = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&a)}
	}
	return requests
}

func (r *LightrunJavaAgentReconciler) mapStatefulSetToAgent(ctx context.Context, obj client.Object) []reconcile.Request {
	statefulSet := obj.(*appsv1.StatefulSet)

	var agents agentv1beta.LightrunJavaAgentList

	if err := r.List(ctx, &agents,
		client.InNamespace(statefulSet.Namespace),
		client.MatchingFields{workloadNameIndexField: statefulSet.Name},
	); err != nil {
		r.Log.Error(err, "could not list LightrunJavaAgentList. "+
			"change to statefulset will not be reconciled.",
			statefulSet.Name, statefulSet.Namespace)
		return nil
	}

	requests := make([]reconcile.Request, len(agents.Items))

	for i, agent := range agents.Items {
		requests[i] = reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(&agent),
		}
	}
	return requests
}

func (r *LightrunJavaAgentReconciler) mapSecretToAgent(ctx context.Context, obj client.Object) []reconcile.Request {
	secret := obj.(*corev1.Secret)

	var lightrunJavaAgentList agentv1beta.LightrunJavaAgentList

	if err := r.List(ctx, &lightrunJavaAgentList,
		client.InNamespace(secret.Namespace),
		client.MatchingFields{secretNameIndexField: secret.Name},
	); err != nil {
		r.Log.Error(err, "could not list LightrunJavaAgentList. "+
			"change to secret will not be reconciled.",
			secret.Name, secret.Namespace)
		return nil
	}

	requests := make([]reconcile.Request, len(lightrunJavaAgentList.Items))

	for i, lightrunJavaAgent := range lightrunJavaAgentList.Items {
		requests[i] = reconcile.Request{
			NamespacedName: client.ObjectKeyFromObject(&lightrunJavaAgent),
		}
	}
	return requests
}

func (r *LightrunJavaAgentReconciler) releaseContainerImages(ctx context.Context, workload client.Object, fieldManager string) error {
	managedFields, released, err := withoutContainerImages(workload.GetManagedFields(), fieldManager)
	if err != nil || !released {
		return err
	}
	patch := optimisticMergeFrom(workload)
	workload.SetManagedFields(managedFields)
	if err := r.Patch(ctx, workload, patch); err != nil {
		return err
	}
	r.Log.Info("Released ownership of application container images", "name", workload.GetName(), "namespace", workload.GetNamespace(), "fieldManager", fieldManager)
	return nil
}

func optimisticMergeFrom(obj client.Object) client.Patch {
	// A JSON merge patch replaces the whole containers list and drops fields this client version does not know.
	return client.StrategicMergeFrom(obj.DeepCopyObject().(client.Object), client.MergeFromWithOptimisticLock{})
}

func appliedContainers(entry *metav1.ManagedFieldsEntry, fieldManager string) (map[string]interface{}, map[string]interface{}, error) {
	if entry.Manager != fieldManager || entry.Operation != metav1.ManagedFieldsOperationApply || entry.Subresource != "" || entry.FieldsV1 == nil {
		return nil, nil, nil
	}
	fields := map[string]interface{}{}
	if err := json.Unmarshal(entry.FieldsV1.Raw, &fields); err != nil {
		return nil, nil, err
	}
	value, _, err := unstructured.NestedFieldNoCopy(fields, "f:spec", "f:template", "f:spec", "f:containers")
	if err != nil {
		return nil, nil, err
	}
	containers, _ := value.(map[string]interface{})
	return fields, containers, nil
}

func withoutContainerImages(managedFields []metav1.ManagedFieldsEntry, fieldManager string) ([]metav1.ManagedFieldsEntry, bool, error) {
	result := make([]metav1.ManagedFieldsEntry, len(managedFields))
	released := false
	for i := range managedFields {
		managedFields[i].DeepCopyInto(&result[i])
		fields, containers, err := appliedContainers(&result[i], fieldManager)
		if err != nil {
			return nil, false, err
		}
		changed := false
		for _, value := range containers {
			container, ok := value.(map[string]interface{})
			if !ok {
				continue
			}
			if _, owned := container["f:image"]; owned {
				delete(container, "f:image")
				changed = true
			}
		}
		if !changed {
			continue
		}
		if result[i].FieldsV1.Raw, err = json.Marshal(fields); err != nil {
			return nil, false, err
		}
		released = true
	}
	return result, released, nil
}

func (r *LightrunJavaAgentReconciler) unpatchDeselected(ctx context.Context, workload client.Object, podSpec *corev1.PodSpec, selector []string) error {
	patch := optimisticMergeFrom(workload)
	before := podSpec.DeepCopy()
	for i := range podSpec.Containers {
		if !containsString(selector, podSpec.Containers[i].Name) {
			r.unpatchJavaToolEnv(workload.GetAnnotations(), &podSpec.Containers[i])
		}
	}
	if equality.Semantic.DeepEqual(before, podSpec) {
		return nil
	}
	return r.Patch(ctx, workload, patch)
}

func (r *LightrunJavaAgentReconciler) detachWorkload(ctx context.Context, workload client.Object, podSpec *corev1.PodSpec, kind, fieldManager string) error {
	envPatch := optimisticMergeFrom(workload)
	annotations := workload.GetAnnotations()
	for i := range podSpec.Containers {
		r.unpatchJavaToolEnv(annotations, &podSpec.Containers[i])
	}
	delete(annotations, annotationPatchedEnvName)
	delete(annotations, annotationPatchedEnvValue)
	if err := r.Patch(ctx, workload, envPatch); err != nil {
		return err
	}
	empty := &unstructured.Unstructured{}
	empty.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind(kind))
	empty.SetName(workload.GetName())
	empty.SetNamespace(workload.GetNamespace())
	return r.Patch(ctx, empty, client.Apply, client.FieldOwner(fieldManager), client.ForceOwnership)
}

func (r *LightrunJavaAgentReconciler) workloadPatchError(ctx context.Context, instance *agentv1beta.LightrunJavaAgent, err error) (reconcile.Result, error) {
	if apierrors.IsConflict(err) {
		r.Log.V(1).Info("workload changed during reconcile, will retry", "lightrunJavaAgent", instance.Name)
		return reconcile.Result{Requeue: true}, nil
	}
	r.Log.Error(err, "failed to patch workload", "lightrunJavaAgent", instance.Name)
	return r.errorStatus(ctx, instance, err)
}

func (r *LightrunJavaAgentReconciler) addFinalizer(ctx context.Context, lightrunJavaAgent *agentv1beta.LightrunJavaAgent, finalizerName string) error {
	patch := client.MergeFrom(lightrunJavaAgent.DeepCopy())
	lightrunJavaAgent.ObjectMeta.Finalizers = append(lightrunJavaAgent.ObjectMeta.Finalizers, finalizerName)
	err := r.Patch(ctx, lightrunJavaAgent, patch)
	return err
}

func (r *LightrunJavaAgentReconciler) removeFinalizer(ctx context.Context, lightrunJavaAgent *agentv1beta.LightrunJavaAgent, finalizerName string) error {
	patch := client.MergeFrom(lightrunJavaAgent.DeepCopy())
	lightrunJavaAgent.ObjectMeta.Finalizers = removeString(lightrunJavaAgent.ObjectMeta.Finalizers, finalizerName)
	err := r.Patch(ctx, lightrunJavaAgent, patch)
	return err
}

func (r *LightrunJavaAgentReconciler) successStatus(ctx context.Context, instance *agentv1beta.LightrunJavaAgent, reconcileType string) (reconcile.Result, error) {
	condition := metav1.Condition{
		Type:               reconcileType,
		LastTransitionTime: metav1.Now(),
		ObservedGeneration: instance.GetGeneration(),
		Reason:             "reconcileSucceeded",
		Status:             metav1.ConditionTrue,
	}
	SetStatusCondition(&instance.Status.Conditions, condition)
	instance.Status.WorkloadStatus = r.findLastConditionType(&instance.Status.Conditions)
	err := r.Status().Update(ctx, instance)
	if err != nil {
		if apierrors.IsConflict(err) {
			r.Log.V(2).Info("unable to update status for", "object version", instance.GetResourceVersion(), "resource version expired, will trigger another reconcile cycle", "")
			return reconcile.Result{Requeue: true}, nil
		} else {
			r.Log.Error(err, "unable to update status for", "object", instance)
		}
		return reconcile.Result{}, err
	}

	return reconcile.Result{}, nil
}

func (r *LightrunJavaAgentReconciler) errorStatus(ctx context.Context, instance *agentv1beta.LightrunJavaAgent, origError error) (reconcile.Result, error) {

	condition := metav1.Condition{
		Type:               reconcileTypeNotProgressing,
		LastTransitionTime: metav1.Now(),
		Message:            origError.Error(),
		ObservedGeneration: instance.GetGeneration(),
		Reason:             "reconcileFailed",
		Status:             metav1.ConditionTrue,
	}
	SetStatusCondition(&instance.Status.Conditions, condition)
	instance.Status.WorkloadStatus = r.findLastConditionType(&instance.Status.Conditions)
	err := r.Status().Update(ctx, instance)
	if err != nil {
		if apierrors.IsConflict(err) {
			r.Log.Info("unable to update status for", "object version", instance.GetResourceVersion(), "resource version expired, will trigger another reconcile cycle", "")
			return reconcile.Result{Requeue: true}, nil
		} else {
			r.Log.Error(err, "unable to update status for", "object", instance)
		}
		return reconcile.Result{}, err
	}

	return reconcile.Result{}, origError
}

func (r *LightrunJavaAgentReconciler) findLastConditionType(conditions *[]metav1.Condition) string {
	index := -1
	var ts metav1.Time
	for i, cond := range *conditions {
		if index == -1 {
			index = i
			ts = cond.LastTransitionTime
			continue
		}
		if ts.Before(&cond.LastTransitionTime) {
			ts = cond.LastTransitionTime
			index = i
		}
	}
	return (*conditions)[index].Type
}

func containsString(slice []string, s string) bool {
	for _, item := range slice {
		if item == s {
			return true
		}
	}
	return false
}

func removeString(slice []string, s string) (result []string) {
	for _, item := range slice {
		if item == s {
			continue
		}
		result = append(result, item)
	}
	return
}

func parseAgentConfig(config map[string]string) string {
	var cm_data string
	var keys []string
	// sort keys to preserve order in hash
	for k := range config {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		cm_data = cm_data + k + "=" + config[k] + "\n"
	}
	return cm_data
}

func populateTags(tags []string, name string, metadata *AgentMetadata) {
	newTags := []Tag{}
	for _, tag := range tags {
		newTags = append(newTags, Tag{Name: tag})
	}
	metadata.Registration.DisplayName = name
	metadata.Registration.Tags = newTags
}

func hash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

func SetStatusCondition(conditions *[]metav1.Condition, newCondition metav1.Condition) {
	if conditions == nil {
		return
	}
	existingCondition := meta.FindStatusCondition(*conditions, newCondition.Type)
	if existingCondition == nil {
		if newCondition.LastTransitionTime.IsZero() {
			newCondition.LastTransitionTime = metav1.NewTime(time.Now())
		}
		*conditions = append(*conditions, newCondition)
		return
	}

	existingCondition.Status = newCondition.Status
	if !newCondition.LastTransitionTime.IsZero() {
		existingCondition.LastTransitionTime = newCondition.LastTransitionTime
	} else {
		existingCondition.LastTransitionTime = metav1.NewTime(time.Now())
	}

	existingCondition.Reason = newCondition.Reason
	existingCondition.Message = newCondition.Message
	existingCondition.ObservedGeneration = newCondition.ObservedGeneration
}

func agentEnvVarArgument(mountPath string, agentCliFlags string) (string, error) {
	agentArg := "-agentpath:" + mountPath + "/agent/lightrun_agent.so"
	if agentCliFlags != "" {
		agentArg += "=" + agentCliFlags
		if len(agentArg) > 1024 {
			return "", errors.New("agentpath with agentCliFlags has more than 1024 chars. This is a limitation of Java")
		}
	}
	return agentArg, nil
}

// Return index if the env var in the []corev1.EnvVar, otherwise -1
func findEnvVarIndex(envVarName string, envVarList []corev1.EnvVar) int {
	for i, envVar := range envVarList {
		if envVar.Name == envVarName {
			return i
		}
	}
	return -1
}
