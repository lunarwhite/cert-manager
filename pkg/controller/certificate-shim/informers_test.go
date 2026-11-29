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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	gwapi "sigs.k8s.io/gateway-api/apis/v1"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
)

type fakeInformer struct {
	cache.SharedIndexInformer
	indexer cache.Indexer
	synced  bool
}

func (f fakeInformer) GetIndexer() cache.Indexer { return f.indexer }
func (f fakeInformer) HasSynced() bool           { return f.synced }

func Test_CertificateDeletedHandler(t *testing.T) {
	gateway := func(namespace, name, uid, secretName string) *gwapi.Gateway {
		return &gwapi.Gateway{
			Namespace: namespace,
			Name:      name,
			UID:       types.UID(uid),
			Spec: gwapi.GatewaySpec{Listeners: []gwapi.Listener{{
				TLS: &gwapi.ListenerTLSConfig{CertificateRefs: []gwapi.SecretObjectReference{{Name: gwapi.ObjectName(secretName)}}},
			}}},
		}
	}
	deleting := func(gw *gwapi.Gateway) *gwapi.Gateway {
		gw.DeletionTimestamp = new(metav1.Now())
		return gw
	}

	// The deleted Certificate is gw-tls with spec.secretName other-tls, so a
	// handler keyed on spec.secretName would pick up gateway-3 instead of
	// gateway-2. Its controller ref carries old-uid while the cached
	// gateway-1 has new-uid, so a handler matching on UID would see it gone.
	gatewayRef := metav1.NewControllerRef(&gwapi.Gateway{Namespace: "namespace-1", Name: "gateway-1", UID: "old-uid"}, gatewayGVK)
	refused := gateway("namespace-1", "gateway-2", "", "gw-tls")
	refusedKey := types.NamespacedName{Namespace: "namespace-1", Name: "gateway-2"}

	tests := []struct {
		name      string
		ref       *metav1.OwnerReference
		gateways  []*gwapi.Gateway
		notSynced bool
		want      []types.NamespacedName
	}{
		{
			name: "controller gone: only same-namespace objects that reference the Certificate's name are requeued",
			ref:  gatewayRef,
			gateways: []*gwapi.Gateway{
				refused,
				gateway("namespace-1", "gateway-3", "", "other-tls"),
				gateway("namespace-2", "gateway-4", "", "gw-tls"),
			},
			want: []types.NamespacedName{refusedKey},
		},
		{
			name:     "controller cached and still references the name: nothing is requeued",
			ref:      gatewayRef,
			gateways: []*gwapi.Gateway{gateway("namespace-1", "gateway-1", "new-uid", "gw-tls"), refused},
		},
		{
			name:     "controller being deleted: everything that references the name is requeued",
			ref:      gatewayRef,
			gateways: []*gwapi.Gateway{deleting(gateway("namespace-1", "gateway-1", "new-uid", "gw-tls")), refused},
			want:     []types.NamespacedName{{Namespace: "namespace-1", Name: "gateway-1"}, refusedKey},
		},
		{
			name:     "controller no longer references the name: the refused object is requeued",
			ref:      gatewayRef,
			gateways: []*gwapi.Gateway{gateway("namespace-1", "gateway-1", "new-uid", "unrelated-tls"), refused},
			want:     []types.NamespacedName{refusedKey},
		},
		{
			name:     "orphan: nothing is requeued",
			gateways: []*gwapi.Gateway{refused},
		},
		{
			name:     "ListenerSet controller while ListenerSets aren't watched: nothing is requeued",
			ref:      metav1.NewControllerRef(&gwapi.ListenerSet{Namespace: "namespace-1", Name: "ls-1"}, listenerSetGVK),
			gateways: []*gwapi.Gateway{refused},
		},
		{
			name:      "Gateways cache not synced: nothing is requeued",
			ref:       gatewayRef,
			gateways:  []*gwapi.Gateway{refused},
			notSynced: true,
		},
		{
			name: "Gateway controller from another API group: nothing is requeued",
			ref: &metav1.OwnerReference{
				APIVersion: "networking.istio.io/v1",
				Kind:       "Gateway",
				Name:       "gateway-1",
				UID:        "old-uid",
				Controller: new(true),
			},
			gateways: []*gwapi.Gateway{refused},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
			for _, gw := range test.gateways {
				require.NoError(t, indexer.Add(gw))
			}
			queue := workqueue.NewTyped[types.NamespacedName]()
			defer queue.ShutDown()

			handler := CertificateDeletedHandler(queue, indexer, ControllerCaches{
				Gateways: fakeInformer{indexer: indexer, synced: !test.notSynced},
			})

			crt := &cmapi.Certificate{
				Namespace: "namespace-1",
				Name:      "gw-tls",
				Spec:      cmapi.CertificateSpec{SecretName: "other-tls"},
			}
			if test.ref != nil {
				crt.OwnerReferences = []metav1.OwnerReference{*test.ref}
			}

			handler.OnDelete(cache.DeletedFinalStateUnknown{Key: "namespace-1/gw-tls", Obj: crt})

			var got []types.NamespacedName
			for queue.Len() > 0 {
				key, _ := queue.Get()
				got = append(got, key)
				queue.Done(key)
			}
			assert.ElementsMatch(t, test.want, got)
		})
	}
}
