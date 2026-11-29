/*
Copyright 2026 The cert-manager Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package shimhelper

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
)

// ControllerCaches holds the informers of the Certificate controller kinds a
// shim can see. A nil field means the shim doesn't watch that kind.
type ControllerCaches struct {
	Ingresses    cache.SharedIndexInformer
	Gateways     cache.SharedIndexInformer
	ListenerSets cache.SharedIndexInformer
}

func (c ControllerCaches) forRef(ref *metav1.OwnerReference) cache.SharedIndexInformer {
	switch schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).GroupKind() {
	case ingressV1GVK.GroupKind():
		return c.Ingresses
	case gatewayGVK.GroupKind():
		return c.Gateways
	case listenerSetGVK.GroupKind():
		return c.ListenerSets
	}
	return nil
}

// CertificateDeletedHandler requeues the objects a deleted Certificate was
// blocking: buildCertificates looks a Certificate up by its TLS Secret's name
// and refuses one it doesn't control. It only acts when the Certificate's
// controller is an Ingress, Gateway or ListenerSet in controllers that is gone,
// being deleted or no longer uses the name; a controller that still uses it
// keeps its claim on the name, and orphans and Certificates controlled by
// anything else are left to whoever manages them.
func CertificateDeletedHandler(queue workqueue.TypedInterface[types.NamespacedName], objects cache.Indexer, controllers ControllerCaches) cache.ResourceEventHandler {
	return cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = tombstone.Obj
			}
			crt, ok := obj.(*cmapi.Certificate)
			if !ok {
				return
			}
			ref := metav1.GetControllerOf(crt)
			if ref == nil {
				return
			}
			owners := controllers.forRef(ref)
			// Event handlers run before mustSync is awaited, and an unsynced
			// cache would make a live controller look gone.
			if owners == nil || !owners.HasSynced() {
				return
			}
			cached, _, _ := owners.GetIndexer().GetByKey(cache.NewObjectName(crt.Namespace, ref.Name).String())
			if owner, ok := cached.(metav1.Object); ok && owner.GetDeletionTimestamp() == nil && secretNameUsedIn(crt.Name, owner) {
				return
			}
			objs, err := objects.ByIndex(cache.NamespaceIndex, crt.Namespace)
			if err != nil {
				utilruntime.HandleError(fmt.Errorf("listing objects that reference Certificate %s/%s: %w", crt.Namespace, crt.Name, err))
				return
			}
			for _, o := range objs {
				if ingLike, ok := o.(metav1.Object); ok && secretNameUsedIn(crt.Name, ingLike) {
					queue.Add(types.NamespacedName{Namespace: ingLike.GetNamespace(), Name: ingLike.GetName()})
				}
			}
		},
	}
}
