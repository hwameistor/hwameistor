package volumegroup

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	log "github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	runtimecache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apisv1alpha1 "github.com/hwameistor/hwameistor/pkg/apis/hwameistor/v1alpha1"
	"github.com/hwameistor/hwameistor/pkg/local-storage/common"
	"github.com/hwameistor/hwameistor/pkg/local-storage/utils"
	utils2 "github.com/hwameistor/hwameistor/pkg/utils"
)

const (
	volumeGroupFinalizer = "hwameistor.io/localvolumegroup-protection"
)

type manager struct {
	apiClient      client.Client
	informersCache runtimecache.Cache

	logger    *log.Entry
	nameSpace string

	lock                  sync.Mutex
	localVolumeGroupQueue *common.TaskQueue
	localVolumeQueue      *common.TaskQueue
	pvcQueue              *common.TaskQueue
	podQueue              *common.TaskQueue

	// lv -> volumeGroup
	localVolumeToVolumeGroups map[string]string
	// pvc[namespace/name] -> volumeGroup
	pvcToVolumeGroups map[string]string
	// pod[namespace/name] -> volumeGroup
	podToVolumeGroups map[string]string
}

func namespacedName(namespace string, name string) string {
	return fmt.Sprintf("%s/%s", namespace, name)
}

// return: namespace, name
func parseNamespacedName(nn string) (string, string) {
	items := strings.Split(nn, "/")
	if len(items) == 0 {
		return "", ""
	}
	if len(items) == 1 {
		return "", items[0]
	}
	return items[0], items[1]
}

func NewManager(cli client.Client, informersCache runtimecache.Cache) apisv1alpha1.VolumeGroupManager {
	return &manager{
		apiClient:                 cli,
		nameSpace:                 utils.GetNamespace(),
		informersCache:            informersCache,
		localVolumeGroupQueue:     common.NewTaskQueue("VolumeGroupQueue", 0),
		pvcQueue:                  common.NewTaskQueue("PVCQueue", 0),
		localVolumeQueue:          common.NewTaskQueue("LocalVolumeQueue", 0),
		podQueue:                  common.NewTaskQueue("PodQueue", 0),
		pvcToVolumeGroups:         make(map[string]string),
		localVolumeToVolumeGroups: make(map[string]string),
		podToVolumeGroups:         make(map[string]string),
		logger:                    log.WithField("Module", "LocalVolumeGroupManager"),
	}
}

func (m *manager) debug() {
	m.logger.WithFields(log.Fields{
		"pvcToVg": m.pvcToVolumeGroups,
		"lvToVg":  m.localVolumeToVolumeGroups,
		"podToVg": m.podToVolumeGroups,
	}).Debug(" === DUMP ===")
}

func (m *manager) Init(stopCh <-chan struct{}) {
	volueGroupInformer, err := m.informersCache.GetInformer(context.TODO(), &apisv1alpha1.LocalVolumeGroup{})
	if err != nil {
		m.logger.WithError(err).Fatal("Failed to initiate informer for LocalVolumeGroup")
	}
	volueGroupInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    m.handleLocalVolumeGroupEventAdd,
		DeleteFunc: m.handleLocalVolumeGroupEventDelete,
		UpdateFunc: m.handleLocalVolumeGroupEventUpdate,
	})

	lvInformer, err := m.informersCache.GetInformer(context.TODO(), &apisv1alpha1.LocalVolume{})
	if err != nil {
		m.logger.WithError(err).Fatal("Failed to initiate informer for LocalVolume")
	}
	lvInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    m.handleLocalVolumeEventAdd,
		DeleteFunc: m.handleLocalVolumeEventDelete,
		UpdateFunc: m.handleLocalVolumeEventUpdate,
	})

	pvcInformer, err := m.informersCache.GetInformer(context.TODO(), &corev1.PersistentVolumeClaim{})
	if err != nil {
		m.logger.WithError(err).Fatal("Failed to initiate informer for PersistentVolumeClaim")
	}
	pvcInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    m.handlePVCEventAdd,
		UpdateFunc: m.handlePVCEventUpdate,
		DeleteFunc: m.handlePVCEventDelete,
	})

	podInformer, err := m.informersCache.GetInformer(context.TODO(), &corev1.Pod{})
	if err != nil {
		m.logger.WithError(err).Fatal("Failed to initiate informer for Pod")
	}

	podInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    m.handlePodEventAdd,
		DeleteFunc: m.handlePodEventDelete,
	})

	go m.startLocalVolumeGroupWorker(stopCh)
	go m.startLocalVolumeWorker(stopCh)
	go m.startPVCWorker(stopCh)
	go m.startPodWorker(stopCh)

}

func (m *manager) GetLocalVolumeGroupByName(lvgName string) (*apisv1alpha1.LocalVolumeGroup, error) {
	lvg := &apisv1alpha1.LocalVolumeGroup{}
	err := m.apiClient.Get(
		context.TODO(),
		types.NamespacedName{Name: lvgName},
		lvg)
	return lvg, err
}

func (m *manager) GetLocalVolumeByLocalVolumeGroup(lvg *apisv1alpha1.LocalVolumeGroup) ([]*apisv1alpha1.LocalVolume, error) {
	if len(lvg.Spec.Volumes) == 0 {
		return nil, nil
	}

	lvList := &apisv1alpha1.LocalVolumeList{}
	if err := m.apiClient.List(context.TODO(), lvList); err != nil {
		return nil, err
	}

	var volumes []*apisv1alpha1.LocalVolume

	for _, volume := range lvList.Items {
		if volume.Spec.VolumeGroup == lvg.Name {
			volumes = append(volumes, volume.DeepCopy())
		}
	}
	return volumes, nil
}

func (m *manager) GetLocalVolumeGroupByLocalVolume(lvName string) (*apisv1alpha1.LocalVolumeGroup, error) {
	lvg := &apisv1alpha1.LocalVolumeGroup{}
	err := m.apiClient.Get(
		context.TODO(),
		types.NamespacedName{Name: m.localVolumeToVolumeGroups[lvName]},
		lvg)
	return lvg, err
}

func (m *manager) GetLocalVolumeGroupByPVC(pvcNamespace string, pvcName string) (*apisv1alpha1.LocalVolumeGroup, error) {
	lvg := apisv1alpha1.LocalVolumeGroup{}
	lvgName := m.pvcToVolumeGroups[namespacedName(pvcNamespace, pvcName)]
	if err := m.apiClient.Get(context.TODO(), types.NamespacedName{Name: lvgName}, &lvg); err != nil {
		return nil, err
	}
	return &lvg, nil
}

func (m *manager) handleLocalVolumeGroupEventAdd(obj interface{}) {
	instance, ok := obj.(*apisv1alpha1.LocalVolumeGroup)
	if ok {
		m.localVolumeGroupQueue.Add(instance.Name)
	}
}

func (m *manager) handleLocalVolumeGroupEventDelete(obj interface{}) {
	m.handleLocalVolumeGroupEventAdd(obj)
}

func (m *manager) handleLocalVolumeGroupEventUpdate(_, newObj interface{}) {
	m.handleLocalVolumeGroupEventAdd(newObj)
}

func (m *manager) handleLocalVolumeEventAdd(obj interface{}) {
	instance := obj.(*apisv1alpha1.LocalVolume)

	if err := m.addLocalVolume(instance); err != nil {
		m.localVolumeQueue.Add(instance.Name)
	}
}

func (m *manager) handleLocalVolumeEventDelete(obj interface{}) {
	instance, ok := utils2.DeletedObject[*apisv1alpha1.LocalVolume](obj)
	if !ok {
		return
	}

	if err := m.deleteLocalVolume(instance.Name); err != nil {
		m.localVolumeQueue.Add(instance.Name)
	}
}

func (m *manager) handleLocalVolumeEventUpdate(_, newObj interface{}) {
	instance := newObj.(*apisv1alpha1.LocalVolume)
	if err := m.addLocalVolume(instance); err != nil {
		m.localVolumeQueue.Add(instance.Name)
	}
}

func (m *manager) handlePVCEventAdd(obj interface{}) {
	instance := obj.(*corev1.PersistentVolumeClaim)
	if !m.isHwameiStorPVC(instance) {
		return
	}
	if err := m.addPVC(instance); err != nil {
		m.pvcQueue.Add(namespacedName(instance.Namespace, instance.Name))
	}
}

func (m *manager) handlePVCEventUpdate(_, obj interface{}) {
	m.handlePVCEventAdd(obj)
}

func (m *manager) handlePVCEventDelete(obj interface{}) {
	instance, ok := utils2.DeletedObject[*corev1.PersistentVolumeClaim](obj)
	if !ok {
		return
	}
	if !m.isHwameiStorPVC(instance) {
		return
	}
	if err := m.deletePVC(instance.Namespace, instance.Name); err != nil {
		m.pvcQueue.Add(namespacedName(instance.Namespace, instance.Name))
	}
}

func (m *manager) handlePodEventAdd(obj interface{}) {
	instance := obj.(*corev1.Pod)
	if !m.isHwameiStorPod(instance) {
		return
	}
	if err := m.addPod(instance); err != nil {
		m.podQueue.Add(namespacedName(instance.Namespace, instance.Name))
	}
}

func (m *manager) handlePodEventDelete(obj interface{}) {
	instance, ok := utils2.DeletedObject[*corev1.Pod](obj)
	if !ok {
		return
	}
	if !m.isHwameiStorPod(instance) {
		return
	}
	if err := m.deletePod(instance.Namespace, instance.Name); err != nil {
		m.podQueue.Add(namespacedName(instance.Namespace, instance.Name))
	}
}

func (m *manager) isHwameiStorPVC(pvc *corev1.PersistentVolumeClaim) bool {
	if pvc.Spec.StorageClassName == nil {
		return false
	}
	sc := &storagev1.StorageClass{}
	err := m.apiClient.Get(context.TODO(), types.NamespacedName{Name: *pvc.Spec.StorageClassName}, sc)
	if err != nil {
		if errors.IsNotFound(err) {
			m.logger.WithFields(log.Fields{"namespace": pvc.Namespace, "pvc": pvc.Name, "storageclass": *pvc.Spec.StorageClassName}).Info("storageclass not found")
			return false
		}
		m.logger.WithFields(log.Fields{"namespace": pvc.Namespace, "pvc": pvc.Name, "storageclass": *pvc.Spec.StorageClassName}).WithError(err).Error("Failed to fetch storageclass")
		return false
	}
	return sc.Provisioner == apisv1alpha1.CSIDriverName
}

func (m *manager) isHwameiStorPod(pod *corev1.Pod) bool {
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim == nil {
			continue
		}
		pvc := &corev1.PersistentVolumeClaim{}
		err := m.apiClient.Get(context.TODO(), types.NamespacedName{Namespace: pod.Namespace, Name: vol.PersistentVolumeClaim.ClaimName}, pvc)
		if err != nil {
			m.logger.WithFields(log.Fields{"namespace": pod.Namespace, "pvc": vol.PersistentVolumeClaim.ClaimName}).WithError(err).Error("Failed to fetch PVC")
			continue
		}
		if m.isHwameiStorPVC(pvc) {
			return true
		}
	}
	return false
}

func (m *manager) startLocalVolumeGroupWorker(stopCh <-chan struct{}) {
	m.logger.Debug("LocalVolumeGroup Worker is working now")
	go func() {
		for {
			task, shutdown := m.localVolumeGroupQueue.Get()
			if shutdown {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Stop the LocalVolumeGroup task worker")
				break
			}
			if err := m.processLocalVolumeGroup(task); err != nil {
				m.logger.WithFields(log.Fields{"task": task, "error": err.Error()}).Error("Failed to process LocalVolumeGroup task, retry later ...")
				m.localVolumeGroupQueue.AddRateLimited(task)
			} else {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Completed a LocalVolumeGroup task.")
				m.localVolumeGroupQueue.Forget(task)
			}
			m.localVolumeGroupQueue.Done(task)
		}
	}()

	<-stopCh
	m.localVolumeGroupQueue.Shutdown()
}

func (m *manager) startLocalVolumeWorker(stopCh <-chan struct{}) {
	m.logger.Debug("LocalVolume Worker is working now")
	go func() {
		for {
			task, shutdown := m.localVolumeQueue.Get()
			if shutdown {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Stop the LocalVolume task worker")
				break
			}
			if err := m.processLocalVolume(task); err != nil {
				m.logger.WithFields(log.Fields{"task": task, "error": err.Error()}).Error("Failed to process LocalVolume task, retry later ...")
				m.localVolumeQueue.AddRateLimited(task)
			} else {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Completed a LocalVolume task.")
				m.localVolumeQueue.Forget(task)
			}
			m.localVolumeQueue.Done(task)
		}
	}()

	<-stopCh
	m.localVolumeQueue.Shutdown()
}

func (m *manager) startPVCWorker(stopCh <-chan struct{}) {
	m.logger.Debug("PVC Worker is working now")
	go func() {
		for {
			task, shutdown := m.pvcQueue.Get()
			if shutdown {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Stop the PVC task worker")
				break
			}
			if err := m.processPVC(task); err != nil {
				m.logger.WithFields(log.Fields{"task": task, "error": err.Error()}).Error("Failed to process PVC task, retry later ...")
				m.pvcQueue.AddRateLimited(task)
			} else {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Completed a PVC task.")
				m.pvcQueue.Forget(task)
			}
			m.pvcQueue.Done(task)
		}
	}()

	<-stopCh
	m.pvcQueue.Shutdown()
}

func (m *manager) startPodWorker(stopCh <-chan struct{}) {
	m.logger.Debug("Pod Worker is working now")
	go func() {
		for {
			task, shutdown := m.podQueue.Get()
			if shutdown {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Stop the Pod task worker")
				break
			}
			if err := m.processPod(task); err != nil {
				m.logger.WithFields(log.Fields{"task": task, "error": err.Error()}).Error("Failed to process Pod task, retry later ...")
				m.podQueue.AddRateLimited(task)
			} else {
				m.logger.WithFields(log.Fields{"task": task}).Debug("Completed a Pod task.")
				m.podQueue.Forget(task)
			}
			m.podQueue.Done(task)
		}
	}()

	<-stopCh
	m.podQueue.Shutdown()
}

func (m *manager) ReconcileVolumeGroup(lvgName string) {
	m.localVolumeGroupQueue.Add(lvgName)
}

func (m *manager) processLocalVolumeGroup(lvgName string) error {
	lvg, err := m.GetLocalVolumeGroupByName(lvgName)
	if err != nil {
		if errors.IsNotFound(err) {
			m.cleanCacheForLocalVolumeGroup(lvgName)
			return nil
		}
		return err
	}

	if lvg.DeletionTimestamp != nil {
		return m.releaseLocalVolumeGroup(lvg)
	}
	if len(lvg.Spec.Volumes) == 0 {
		return m.deleteLocalVolumeGroup(lvg)
	}

	// make sure pvc and localvolume are consistent in the LVG
	if yes, err := m.checkAndCorrectVolumeConsistent(lvg); yes {
		return err
	}

	return m.updateLocalVolumeGroup(lvg)
}

func (m *manager) checkAndCorrectVolumeConsistent(lvg *apisv1alpha1.LocalVolumeGroup) (bool, error) {

	removeEmptyVolume := func(lvg *apisv1alpha1.LocalVolumeGroup) (bool, error) {
		var updateVolumes []apisv1alpha1.VolumeInfo
		for _, vol := range lvg.Spec.Volumes {
			if vol.LocalVolumeName == "" || vol.PersistentVolumeClaimName == "" {
				m.logger.WithFields(log.Fields{"lvg": lvg.Name, "volume": vol, "pvcName": vol.PersistentVolumeClaimName}).Debug("Found empty volume info in LVG, remove it now")
				continue
			}
			updateVolumes = append(updateVolumes, apisv1alpha1.VolumeInfo{PersistentVolumeClaimName: vol.PersistentVolumeClaimName, LocalVolumeName: vol.LocalVolumeName})
		}

		updateLVG := lvg.DeepCopy()
		updateLVG.Spec.Volumes = updateVolumes
		return len(updateVolumes) != len(lvg.Spec.Volumes), m.apiClient.Patch(context.TODO(), updateLVG, client.MergeFrom(lvg))
	}

	correctNoneExistVolume := func(lvg *apisv1alpha1.LocalVolumeGroup) (bool, error) {
		var updateVolumes []apisv1alpha1.VolumeInfo
		for _, vol := range lvg.Spec.Volumes {
			localVolume := &apisv1alpha1.LocalVolume{}
			if err := m.apiClient.Get(context.TODO(), types.NamespacedName{Name: vol.LocalVolumeName}, localVolume); err != nil {
				if !errors.IsNotFound(err) {
					m.logger.WithFields(log.Fields{"lvg": lvg.Name, "volume": vol}).Debug("Failed to get localvolume, retry later ...")
					return true, err
				}
				// there are some reasons that we cannot remove none exist localvolume here
				// 1. localvolume is created but not fetched by the client due to cache
				// 2. localvolume is always created later than localvolumegroup when create new localvolume
				// so we leave it here now
				m.logger.WithFields(log.Fields{"lvg": lvg.Name, "volume": vol}).Debug("Found none exist localvolume in LVG, just keep it here")
				updateVolumes = append(updateVolumes, apisv1alpha1.VolumeInfo{PersistentVolumeClaimName: vol.PersistentVolumeClaimName, LocalVolumeName: vol.LocalVolumeName})
				continue

			}
			// compare pvc namespace and name is same with records localvolume
			if localVolume.Spec.PersistentVolumeClaimName != vol.PersistentVolumeClaimName || localVolume.Spec.PersistentVolumeClaimNamespace != lvg.Spec.Namespace {
				m.logger.WithFields(log.Fields{"lvg": lvg.Name, "lvgVolumeInfo": vol, "pvcName": localVolume.Spec.PersistentVolumeClaimName, "pvcNamespace": localVolume.Spec.PersistentVolumeClaimNamespace}).
					Debug("Found inconsistent localvolume/pvc relationship in LVG compared with pvc recorded in LocalVolume, remove it now")
				continue
			}
			updateVolumes = append(updateVolumes, apisv1alpha1.VolumeInfo{PersistentVolumeClaimName: vol.PersistentVolumeClaimName, LocalVolumeName: vol.LocalVolumeName})
		}

		updateLVG := lvg.DeepCopy()
		updateLVG.Spec.Volumes = updateVolumes
		return len(updateVolumes) != len(lvg.Spec.Volumes), m.apiClient.Patch(context.TODO(), updateLVG, client.MergeFrom(lvg))
	}

	if removed, err := removeEmptyVolume(lvg); removed {
		return removed, err
	}

	return correctNoneExistVolume(lvg)
}

func (m *manager) updateLocalVolumeGroup(lvg *apisv1alpha1.LocalVolumeGroup) error {
	m.lock.Lock()
	defer m.lock.Unlock()

	for _, fnlr := range lvg.Finalizers {
		if fnlr == volumeGroupFinalizer {
			for _, vol := range lvg.Spec.Volumes {
				if len(vol.PersistentVolumeClaimName) > 0 {
					m.pvcToVolumeGroups[namespacedName(lvg.Spec.Namespace, vol.PersistentVolumeClaimName)] = lvg.Name
				}
				if len(vol.LocalVolumeName) > 0 {
					m.localVolumeToVolumeGroups[vol.LocalVolumeName] = lvg.Name
				}
			}
			if len(lvg.Spec.Pods) > 0 {
				for _, podName := range lvg.Spec.Pods {
					m.podToVolumeGroups[namespacedName(lvg.Spec.Namespace, podName)] = lvg.Name
				}
			}

			return m.updateLocalVolumeGroupAccessibility(lvg)
		}
	}

	nLvg := lvg.DeepCopy()
	nLvg.Finalizers = append(nLvg.Finalizers, volumeGroupFinalizer)
	patch := client.MergeFrom(lvg)
	return m.apiClient.Patch(context.TODO(), nLvg, patch)
}

func (m *manager) updateLocalVolumeGroupAccessibility(lvg *apisv1alpha1.LocalVolumeGroup) error {
	// check if needed to update group's accessibility
	volumes, err := m.GetLocalVolumeByLocalVolumeGroup(lvg)
	if err != nil {
		m.logger.WithError(err).Error("Fail to get LocalVolume by Group")
		return err
	}

	m.logger.WithField("volumes", len(volumes)).Debugf("found associated volumes in LocalVolumeGroup %s", lvg.Name)
	volumeAccessNodes := map[string][]string{}
	for _, volume := range volumes {
		if volume.Spec.Config != nil {
			for _, replica := range volume.Spec.Config.Replicas {
				m.logger.WithField("LocalVolumeGroup", lvg.Name).Debugf("found replica on host %s from volume %s", replica.Hostname, volume.Name)
				volumeAccessNodes[volume.Name] = append(volumeAccessNodes[volume.Name], replica.Hostname)
			}
		}
	}

	// each volume accessibility should be equal
	var updateAccessNodes []string
	for _, accessNodes := range volumeAccessNodes {
		if updateAccessNodes == nil {
			updateAccessNodes = accessNodes
			sort.Strings(updateAccessNodes)
		}

		sort.Strings(accessNodes)
		if !reflect.DeepEqual(updateAccessNodes, accessNodes) {
			err = fmt.Errorf("found inconsistent node accessibility in LocalVolumeGroup %s", lvg.Name)
			m.logger.WithError(err).WithField("volumeAccessNodes", volumeAccessNodes).Error("failed to update volume group accessibility")
			return err
		}
	}

	// compare if accessibility nodes in lvg are equal to updateAccessNodes
	sort.Strings(lvg.Spec.Accessibility.Nodes)
	if reflect.DeepEqual(lvg.Spec.Accessibility.Nodes, updateAccessNodes) {
		return nil
	}

	// update Group's accessibility nodes
	m.logger.WithFields(log.Fields{"volumeGroup": lvg.Name, "originAccessibilityNodes": lvg.Spec.Accessibility.Nodes, "updateAccessibilityNodes": updateAccessNodes}).Debugf("update LocalVolumeGroup accessibility nddes")
	nLvg := lvg.DeepCopy()
	nLvg.SetAccessibilityNodes(updateAccessNodes)
	return m.apiClient.Patch(context.TODO(), nLvg, client.MergeFrom(lvg))
}

func (m *manager) deleteLocalVolumeGroup(lvg *apisv1alpha1.LocalVolumeGroup) error {
	if len(lvg.Spec.Volumes) > 0 {
		return fmt.Errorf("volumes not empty")
	}

	m.cleanCacheForLocalVolumeGroup(lvg.Name)

	return m.apiClient.Delete(context.TODO(), lvg)
}

func (m *manager) releaseLocalVolumeGroup(lvg *apisv1alpha1.LocalVolumeGroup) error {
	m.cleanCacheForLocalVolumeGroup(lvg.Name)

	for _, fnlr := range lvg.Finalizers {
		if fnlr == volumeGroupFinalizer {
			nLvg := lvg.DeepCopy()
			nLvg.Finalizers = []string{}
			patch := client.MergeFrom(lvg)
			return m.apiClient.Patch(context.TODO(), nLvg, patch)
		}
	}
	return fmt.Errorf("not found finalizer")
}

func (m *manager) cleanCacheForLocalVolumeGroup(name string) {
	m.lock.Lock()
	defer m.lock.Unlock()

	newLvToLvgMap := map[string]string{}
	for key, value := range m.localVolumeToVolumeGroups {
		if value != name {
			newLvToLvgMap[key] = value
		}
	}
	m.localVolumeToVolumeGroups = newLvToLvgMap

	newPvcToLvgMap := map[string]string{}
	for key, value := range m.pvcToVolumeGroups {
		if value != name {
			newPvcToLvgMap[key] = value
		}
	}
	m.pvcToVolumeGroups = newPvcToLvgMap

	newPodToLvgMap := map[string]string{}
	for key, value := range m.podToVolumeGroups {
		if value != name {
			newPodToLvgMap[key] = value
		}
	}
	m.podToVolumeGroups = newPodToLvgMap
}

func (m *manager) cleanCacheForLocalVolume(name string) {
	m.lock.Lock()
	defer m.lock.Unlock()

	delete(m.localVolumeToVolumeGroups, name)
}

func (m *manager) cleanCacheForPVC(namespace string, name string) {
	m.lock.Lock()
	defer m.lock.Unlock()

	delete(m.pvcToVolumeGroups, namespacedName(namespace, name))
}

// func (m *manager) cleanCacheForPod(namespace string, name string) {
// 	m.lock.Lock()
// 	defer m.lock.Unlock()

// 	delete(m.podToVolumeGroups, namespacedName(namespace, name))
// }

func (m *manager) processLocalVolume(lvName string) error {
	lv := &apisv1alpha1.LocalVolume{}
	err := m.apiClient.Get(context.TODO(), types.NamespacedName{Name: lvName}, lv)
	if err != nil {
		if errors.IsNotFound(err) {
			return m.deleteLocalVolume(lv.Name)
		}
		return err
	}

	if lv.Status.State == apisv1alpha1.VolumeStateDeleted {
		return m.deleteLocalVolume(lv.Name)
	}

	return m.addLocalVolume(lv)
}

func (m *manager) addLocalVolume(lv *apisv1alpha1.LocalVolume) error {
	m.lock.Lock()
	defer m.lock.Unlock()

	lvg, err := m.GetLocalVolumeGroupByName(lv.Spec.VolumeGroup)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		m.logger.WithFields(log.Fields{"namespace": lv.Spec.PersistentVolumeClaimNamespace}).WithError(err).Error("addLocalVolume GetLocalVolumeGroupByName err")
		return err
	}

	for i, vol := range lvg.Spec.Volumes {
		if vol.LocalVolumeName == lv.Name {
			if len(lvg.Spec.Accessibility.Nodes) == 0 && len(lv.Spec.Accessibility.Nodes) > 0 {
				lv.Spec.Accessibility.DeepCopyInto(&lvg.Spec.Accessibility)
				return m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{})
			}
			return nil
		}
		if vol.PersistentVolumeClaimName == lv.Spec.PersistentVolumeClaimName && lvg.Spec.Namespace == lv.Spec.PersistentVolumeClaimNamespace {
			// localvolume is just created to serve PVC
			lvg.Spec.Volumes[i].LocalVolumeName = lv.Name
			m.localVolumeToVolumeGroups[lv.Name] = lv.Spec.VolumeGroup
			return m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{})
		}
	}

	m.logger.WithFields(log.Fields{"localvolume": lv.Name, "localvolumegroup": lvg.Name}).Error("Not found the matched PVC")
	return fmt.Errorf("not found matched PVC")
}

func (m *manager) deleteLocalVolume(lvName string) error {
	vol := &apisv1alpha1.LocalVolume{}
	if err := m.apiClient.Get(context.TODO(), types.NamespacedName{Name: lvName}, vol); err != nil {
		if !errors.IsNotFound(err) {
			m.logger.WithFields(log.Fields{"volName": lvName, "error": err.Error()}).Error("Failed to query volume")
			return err
		}
	}
	lvgName, exists := m.localVolumeToVolumeGroups[lvName]
	if !exists {
		return nil
	}

	lvg, err := m.GetLocalVolumeGroupByName(lvgName)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return err
	}

	modified := false
	var associatedVolumes []apisv1alpha1.VolumeInfo
	for i := range lvg.Spec.Volumes {
		if lvg.Spec.Volumes[i].LocalVolumeName != lvName {
			associatedVolumes = append(associatedVolumes, lvg.Spec.Volumes[i])
			continue
		}
		if len(lvg.Spec.Volumes[i].PersistentVolumeClaimName) > 0 {
			associatedVolumes = append(associatedVolumes,
				apisv1alpha1.VolumeInfo{
					PersistentVolumeClaimName: lvg.Spec.Volumes[i].PersistentVolumeClaimName,
				})
		}
		modified = true
	}
	if modified {
		lvg.Spec.Volumes = associatedVolumes
		if err := m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{}); err != nil {
			return err
		}
	}

	m.cleanCacheForLocalVolume(lvName)

	return nil
}

func (m *manager) processPVC(nn string) error {
	namespace, name := parseNamespacedName(nn)
	if len(namespace) == 0 || len(name) == 0 {
		return fmt.Errorf("invalid PVC namespaced name")
	}
	instance := &corev1.PersistentVolumeClaim{}
	err := m.apiClient.Get(context.TODO(), types.NamespacedName{Namespace: namespace, Name: name}, instance)
	if err != nil {
		if errors.IsNotFound(err) {
			return m.deletePVC(namespace, name)
		}
		return err
	}

	if instance.DeletionTimestamp != nil {
		return m.deletePVC(namespace, name)
	}
	return m.addPVC(instance)
}

// We should add pvc to localvolumegroup if pv rebind to this pvc
func (m *manager) addPVC(pvc *corev1.PersistentVolumeClaim) error {
	m.lock.Lock()
	defer m.lock.Unlock()

	if pvc.Status.Phase != corev1.ClaimBound || pvc.Spec.VolumeName == "" {
		return nil
	}

	_, exists := m.pvcToVolumeGroups[namespacedName(pvc.Namespace, pvc.Name)]
	if exists {
		return nil
	}

	// can't find the corresponding localvolumegroup for this pvc, so it must have been rebound
	// we should update lvg to make sure they are consistent with this pvc

	lvgName, exists := m.localVolumeToVolumeGroups[pvc.Spec.VolumeName]
	if !exists {
		return fmt.Errorf("localvolume %s not found in localVolumeToVolumeGroups, retry later", pvc.Spec.VolumeName)
	}

	lvg, err := m.GetLocalVolumeGroupByName(lvgName)
	if err != nil {
		return err
	}

	for i := range lvg.Spec.Volumes {
		if lvg.Spec.Volumes[i].LocalVolumeName == pvc.Spec.VolumeName &&
			(lvg.Spec.Volumes[i].PersistentVolumeClaimName != pvc.Name || lvg.Spec.Namespace != pvc.Namespace) {
			m.logger.WithFields(log.Fields{
				"lvg":             lvgName,
				"oldPvcName":      lvg.Spec.Volumes[i].PersistentVolumeClaimName,
				"oldPvcNamespace": lvg.Spec.Namespace,
				"newPvcName":      pvc.Name,
				"newPvcNamespace": pvc.Namespace,
			}).Info("update lvg with a new pvc")
			lvg.Spec.Volumes[i].PersistentVolumeClaimName = pvc.Name
			lvg.Spec.Namespace = pvc.Namespace
			return m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{})
		}
	}

	return nil
}

func (m *manager) deletePVC(namespace string, name string) error {
	lvgName, exists := m.pvcToVolumeGroups[namespacedName(namespace, name)]
	if !exists {
		return nil
	}
	lvg, err := m.GetLocalVolumeGroupByName(lvgName)
	if err != nil {
		if errors.IsNotFound(err) {
			m.cleanCacheForPVC(namespace, name)
			return nil
		}
		return err
	}

	modified := false
	var associatedVolumes []apisv1alpha1.VolumeInfo
	for i := range lvg.Spec.Volumes {
		if lvg.Spec.Volumes[i].PersistentVolumeClaimName != name || lvg.Spec.Namespace != namespace {
			associatedVolumes = append(associatedVolumes, lvg.Spec.Volumes[i])
			continue
		}
		if len(lvg.Spec.Volumes[i].LocalVolumeName) > 0 {
			associatedVolumes = append(associatedVolumes, apisv1alpha1.VolumeInfo{LocalVolumeName: lvg.Spec.Volumes[i].LocalVolumeName})
		}
		modified = true
	}
	if modified {
		lvg.Spec.Volumes = associatedVolumes
		if err := m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{}); err != nil {
			return err
		}
	}

	m.cleanCacheForPVC(namespace, name)

	return nil
}

func (m *manager) processPod(nn string) error {
	namespace, name := parseNamespacedName(nn)
	if len(namespace) == 0 || len(name) == 0 {
		return fmt.Errorf("invalid Pod namespaced name")
	}
	instance := &corev1.Pod{}
	err := m.apiClient.Get(context.TODO(), types.NamespacedName{Namespace: namespace, Name: name}, instance)
	if err != nil {
		if errors.IsNotFound(err) {
			return m.deletePod(namespace, name)
		}
		return err
	}

	if instance.DeletionTimestamp != nil {
		return m.deletePod(namespace, name)
	}
	return m.addPod(instance)
}

func (m *manager) addPod(_ *corev1.Pod) error {
	// no action

	return nil
}

func (m *manager) deletePod(namespace string, name string) error {
	m.lock.Lock()
	defer m.lock.Unlock()

	podKey := namespacedName(namespace, name)
	lvgName, exists := m.podToVolumeGroups[podKey]
	if !exists {
		return nil
	}

	lvg, err := m.GetLocalVolumeGroupByName(lvgName)
	if err != nil {
		if errors.IsNotFound(err) {
			delete(m.podToVolumeGroups, podKey)
			return nil
		}
		return err
	}
	if lvg.Spec.Namespace != namespace {
		delete(m.podToVolumeGroups, podKey)
		return nil
	}

	var newPods []string
	for _, podName := range lvg.Spec.Pods {
		if podName != name {
			newPods = append(newPods, podName)
		}
	}
	if len(lvg.Spec.Pods) > len(newPods) {
		lvg.Spec.Pods = newPods
		if err := m.apiClient.Update(context.TODO(), lvg, &client.UpdateOptions{}); err != nil {
			return err
		}
	}

	delete(m.podToVolumeGroups, podKey)
	return nil
}
