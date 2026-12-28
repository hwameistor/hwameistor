package utils

import (
	log "github.com/sirupsen/logrus"
	"k8s.io/client-go/tools/cache"
)

// DeletedObject returns the object of an informer delete event. When the watch misses a
// delete, the informer only notices it on the next relist and passes the last known state
// wrapped in a cache.DeletedFinalStateUnknown, so obj is not always a T.
func DeletedObject[T any](obj interface{}) (T, bool) {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	t, ok := obj.(T)
	if !ok {
		log.Errorf("Unexpected object of type %T in an informer delete event", obj)
	}
	return t, ok
}
