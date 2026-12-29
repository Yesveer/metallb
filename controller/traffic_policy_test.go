// SPDX-License-Identifier:Apache-2.0

package main

import (
	"errors"
	"net"
	"testing"

	"github.com/go-kit/log"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"go.universe.tf/metallb/internal/allocator"
	"go.universe.tf/metallb/internal/config"
	"go.universe.tf/metallb/internal/k8s/controllers"
)

func TestForceLocalTrafficPolicy(t *testing.T) {
	tests := []struct {
		desc     string
		disabled bool
		noPools  bool
		patchErr error
		mutate   func(*v1.Service)
		want     bool
		// Allocating the first IP with a non empty allocation key reprocesses all the services.
		wantSync controllers.SyncState
	}{
		{desc: "cluster policy is changed", want: true},
		{desc: "IP already assigned", want: true, mutate: func(s *v1.Service) {
			s.Annotations[AnnotationIPAllocateFromPool] = "default"
			s.Status = statusAssigned([]string{"1.2.3.0"})
		}},
		{desc: "IP already assigned, with the ipMode set by the API server", want: true, mutate: func(s *v1.Service) {
			s.Annotations[AnnotationIPAllocateFromPool] = "default"
			s.Status = statusAssigned([]string{"1.2.3.0"})
			s.Status.LoadBalancer.Ingress[0].IPMode = ptr.To(v1.LoadBalancerIPModeVIP)
		}},
		{desc: "flag disabled", disabled: true},
		{desc: "no IP assigned", noPools: true, wantSync: controllers.SyncStateErrorNoRetry},
		{desc: "patch failure is retried", patchErr: errors.New("conflict"), want: true, wantSync: controllers.SyncStateError},
		{desc: "already local", wantSync: controllers.SyncStateReprocessAll, mutate: func(s *v1.Service) {
			s.Spec.ExternalTrafficPolicy = v1.ServiceExternalTrafficPolicyTypeLocal
		}},
		{desc: "not a load balancer", mutate: func(s *v1.Service) { s.Spec.Type = v1.ServiceTypeNodePort }},
		{desc: "no selector", mutate: func(s *v1.Service) { s.Spec.Selector = nil }},
		{desc: "opted out", mutate: func(s *v1.Service) { s.Annotations[AnnotationKeepTrafficPolicy] = "true" }},
		{desc: "shared IP", wantSync: controllers.SyncStateReprocessAll, mutate: func(s *v1.Service) { s.Annotations[AnnotationAllowSharedIP] = "key" }},
		{desc: "shared IP, deprecated annotation", wantSync: controllers.SyncStateReprocessAll, mutate: func(s *v1.Service) {
			s.Annotations[DeprecatedAnnotationAllowSharedIP] = "key"
		}},
	}
	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			k := &testK8S{t: t, localPolicyErr: test.patchErr}
			c := &controller{ips: allocator.New(noopCallback), client: k, forceLocalTrafficPolicy: !test.disabled}
			l := log.NewNopLogger()
			if !test.noPools {
				c.SetPools(l, &config.Pools{ByName: map[string]*config.Pool{
					"default": {Name: "default", AutoAssign: true, CIDR: []*net.IPNet{ipnet("1.2.3.0/24")}},
				}})
			}
			svc := &v1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "svc", Annotations: map[string]string{}},
				Spec: v1.ServiceSpec{
					Type:                  v1.ServiceTypeLoadBalancer,
					ClusterIPs:            []string{"10.0.0.1"},
					Selector:              map[string]string{"app": "test"},
					ExternalTrafficPolicy: v1.ServiceExternalTrafficPolicyTypeCluster,
				},
			}
			if test.mutate != nil {
				test.mutate(svc)
			}

			got := c.SetBalancer(l, "svc", svc, nil)
			if changed := len(k.localPolicySet) == 1; changed != test.want {
				t.Errorf("traffic policy changed: got %v, want %v", changed, test.want)
			}
			if test.want && k.updateServiceStatus == nil && len(svc.Status.LoadBalancer.Ingress) == 0 {
				t.Error("traffic policy changed without persisting the IP")
			}
			if got != test.wantSync {
				t.Errorf("sync state: got %v, want %v", got, test.wantSync)
			}
		})
	}
}
