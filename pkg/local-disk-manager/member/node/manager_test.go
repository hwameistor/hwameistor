package node

import (
	"testing"

	"github.com/hwameistor/hwameistor/pkg/apis/hwameistor/v1alpha1"
	"github.com/hwameistor/hwameistor/pkg/local-storage/common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestHandleLocalDiskDelete(t *testing.T) {
	disk := &v1alpha1.LocalDisk{
		ObjectMeta: metav1.ObjectMeta{Name: "disk-1"},
		Spec:       v1alpha1.LocalDiskSpec{NodeName: "node-1", Owner: v1alpha1.LocalDiskManager},
	}
	tests := []struct {
		name string
		obj  interface{}
		want bool
	}{
		{name: "local disk", obj: disk, want: true},
		{name: "tombstone", obj: cache.DeletedFinalStateUnknown{Key: "disk-1", Obj: disk}, want: true},
		{name: "tombstone of another type", obj: cache.DeletedFinalStateUnknown{Key: "node-1", Obj: &v1alpha1.LocalDiskNode{}}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &nodeManager{nodeName: "node-1", diskTaskQueue: common.NewTaskQueue("disk", 0)}
			m.handleLocalDiskDelete(tc.obj)
			m.diskTaskQueue.Shutdown()
			task, shutdown := m.diskTaskQueue.Get()
			if got := !shutdown && task == "disk-1"; got != tc.want {
				t.Errorf("disk queued = %v, want %v", got, tc.want)
			}
		})
	}
}
