package utils

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestDeletedObject(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "pod"}}
	tests := []struct {
		name   string
		obj    interface{}
		want   *corev1.Pod
		wantOK bool
	}{
		{name: "object", obj: pod, want: pod, wantOK: true},
		{name: "tombstone", obj: cache.DeletedFinalStateUnknown{Key: "default/pod", Obj: pod}, want: pod, wantOK: true},
		{name: "tombstone of another type", obj: cache.DeletedFinalStateUnknown{Key: "node", Obj: &corev1.Node{}}, wantOK: false},
		{name: "another type", obj: &corev1.Node{}, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := DeletedObject[*corev1.Pod](tc.obj)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("DeletedObject() = %v, %v, want %v, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
