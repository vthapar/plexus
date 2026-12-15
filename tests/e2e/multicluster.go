//go:build e2e

// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	randv1 "github.com/ovn-kubernetes/ovn-kubernetes/go-controller/pkg/crd/routeadvertisements/v1"
	udnv1 "github.com/ovn-kubernetes/ovn-kubernetes/go-controller/pkg/crd/userdefinednetwork/v1"
	vtepv1 "github.com/ovn-kubernetes/ovn-kubernetes/go-controller/pkg/crd/vtep/v1"
	andv1 "github.com/ovn-kubernetes/plexus/api/administrativenetworkdomain/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var _ = Describe("hub and spoke EVPN", Ordered, ContinueOnFailure, func() {
	var hub, spoke *cluster
	var domain *andv1.AdministrativeNetworkDomain
	var hubProbes, spokeProbes map[string]podRef

	BeforeAll(func() {
		var err error
		hub, err = newCluster("hub", *hubKubeconfig)
		Expect(err).NotTo(HaveOccurred())
		spoke, err = newCluster("spoke", *spokeKubeconfig)
		Expect(err).NotTo(HaveOccurred())
		hubProbes, spokeProbes = map[string]podRef{}, map[string]podRef{}
	})

	AfterAll(func(ctx context.Context) {
		if !*cleanup {
			return
		}
		if hub != nil {
			Expect(hub.cleanupPods(ctx)).To(Succeed())
		}
		if spoke != nil {
			Expect(spoke.cleanupPods(ctx)).To(Succeed())
		}
	})

	It("has a ready controller and a spoke Secret without recent connection errors", func(ctx context.Context) {
		pods, err := hub.core.CoreV1().Pods("plexus-system").List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=plexus-controller"})
		Expect(err).NotTo(HaveOccurred())
		Expect(pods.Items).NotTo(BeEmpty(), "Plexus controller is missing")
		controller := pods.Items[0]
		Eventually(func() bool {
			pod, err := hub.getPod(ctx, "plexus-system", controller.Name)
			return err == nil && podReady(pod)
		}, 10*time.Second, time.Second).Should(BeTrue(), "controller pod %s is not ready", controller.Name)
		_, err = hub.core.CoreV1().Secrets("plexus-system").Get(ctx, *spokeName, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "spoke Secret is missing")
		logs, err := hub.controllerLogs(ctx, controller.Name)
		Expect(err).NotTo(HaveOccurred())
		connectionError := regexp.MustCompile(`i/o timeout|connection refused|certificate|TLS`)
		Expect(connectionError.FindAllString(logs, -1)).To(BeEmpty(), "recent controller logs contain spoke connectivity errors")
	})

	It("creates the default AND when absent and waits for Ready", func(ctx context.Context) {
		domain = &andv1.AdministrativeNetworkDomain{}
		err := hub.get(ctx, *andName, domain)
		if apierrors.IsNotFound(err) {
			Expect(hub.client.Create(ctx, defaultAND())).To(Succeed())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Eventually(func() error {
			if err := hub.get(ctx, *andName, domain); err != nil {
				return err
			}
			if !conditionTrue(domain.Status.Conditions, "Ready") {
				return fmt.Errorf("AND %s is not Ready: %v", domain.Name, domain.Status.Conditions)
			}
			return nil
		}, *e2eTimeout, time.Second).Should(Succeed())
		Expect(domain.Spec.Subnets).NotTo(BeEmpty())
	})

	It("creates namespaces and ready CUDNs on scheduled clusters", func(ctx context.Context) {
		Expect(domain).NotTo(BeNil(), "AND setup failed")
		for _, subnet := range domain.Spec.Subnets {
			name := *andName + "-" + subnet.Name
			By("checking hub subnet " + name)
			checkSubnet(ctx, hub, name)
			_, err := spoke.core.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				fmt.Printf("SKIP spoke/%s: subnet is not scheduled to spoke\n", name)
				continue
			}
			Expect(err).NotTo(HaveOccurred())
			By("checking spoke subnet " + name)
			checkSubnet(ctx, spoke, name)
		}
	})

	It("accepts VTEPs and creates RouteAdvertisements for routable subnets", func(ctx context.Context) {
		Expect(domain).NotTo(BeNil(), "AND setup failed")
		for _, cl := range []*cluster{hub, spoke} {
			By("checking " + cl.name)
			vtep := &vtepv1.VTEP{}
			Expect(cl.get(ctx, "nd-vtep", vtep)).To(Succeed())
			Expect(conditionTrue(vtep.Status.Conditions, "Accepted")).To(BeTrue(), "%s VTEP is not Accepted", cl.name)
			hasPublic := false
			for _, subnet := range domain.Spec.Subnets {
				if subnet.Type == andv1.SubnetTypePublic {
					hasPublic = true
				}
			}
			if hasPublic {
				ra := &randv1.RouteAdvertisements{}
				Expect(cl.get(ctx, *andName, ra)).To(Succeed(), "%s RouteAdvertisements is missing", cl.name)
			}
		}
	})

	It("starts probe pods and reads their primary UDN IPs", func(ctx context.Context) {
		Expect(domain).NotTo(BeNil(), "AND setup failed")
		for _, subnet := range domain.Spec.Subnets {
			ns := *andName + "-" + subnet.Name
			hubProbe, err := hub.createPod(ctx, ns)
			Expect(err).NotTo(HaveOccurred())
			ip, err := hub.waitPodIP(ctx, ns, hubProbe.name)
			Expect(err).NotTo(HaveOccurred())
			hubProbe.ip = ip
			hubProbes[subnet.Name] = hubProbe
			if subnet.Type == andv1.SubnetTypeIsolated {
				continue
			}
			_, err = spoke.core.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			Expect(err).NotTo(HaveOccurred())
			spokeProbe, err := spoke.createPod(ctx, ns)
			Expect(err).NotTo(HaveOccurred())
			ip, err = spoke.waitPodIP(ctx, ns, spokeProbe.name)
			Expect(err).NotTo(HaveOccurred())
			spokeProbe.ip = ip
			spokeProbes[subnet.Name] = spokeProbe
		}
		By("waiting for EVPN type-2 and type-3 routes to propagate")
		time.Sleep(30 * time.Second)
	})

	It("blocks traffic from a hub subnet to isolated subnets", func(ctx context.Context) {
		src := sourceSubnet(domain, hubProbes)
		Expect(src).NotTo(BeEmpty(), "no non-isolated hub probe is ready")
		source := hubProbes[src]
		checked := 0
		for _, subnet := range domain.Spec.Subnets {
			if subnet.Type != andv1.SubnetTypeIsolated {
				continue
			}
			checked++
			destination, found := hubProbes[subnet.Name]
			Expect(found).To(BeTrue(), "hub probe for isolated subnet %s is missing", subnet.Name)
			err := hub.ping(ctx, source.namespace, source.name, destination.ip, 1, 2)
			Expect(isPingUnreachable(err)).To(BeTrue(), "hub/%s -> hub/%s must be blocked by isolation; ping result: %v", src, subnet.Name, err)
		}
		if checked == 0 {
			Skip("AND has no isolated subnet")
		}
	})

	It("reports hub cross-subnet routing pending OKEP-6607", func(ctx context.Context) {
		src := sourceSubnet(domain, hubProbes)
		Expect(src).NotTo(BeEmpty(), "no non-isolated hub probe is ready")
		source := hubProbes[src]
		checked := 0
		var knownFailures []string
		for _, subnet := range domain.Spec.Subnets {
			if subnet.Name == src || subnet.Type == andv1.SubnetTypeIsolated {
				continue
			}
			checked++
			destination, found := hubProbes[subnet.Name]
			Expect(found).To(BeTrue(), "hub probe for subnet %s is missing", subnet.Name)
			err := hub.ping(ctx, source.namespace, source.name, destination.ip, 3, 3)
			if err != nil {
				Expect(isPingUnreachable(err)).To(BeTrue(), "hub/%s -> hub/%s probe failed before reachability could be checked: %v", src, subnet.Name, err)
				knownFailures = append(knownFailures, fmt.Sprintf("hub/%s -> hub/%s", src, subnet.Name))
			}
		}
		if checked == 0 {
			Skip("AND has no other routable hub subnet")
		}
		if len(knownFailures) > 0 {
			Skip("OKEP-6607 pending for " + strings.Join(knownFailures, ", "))
		}
	})

	It("reaches a same-subnet spoke pod over EVPN", func(ctx context.Context) {
		src := sharedSubnet(domain, hubProbes, spokeProbes)
		Expect(src).NotTo(BeEmpty(), "no routable subnet has ready probes on both hub and spoke; same-subnet EVPN was not tested")
		source := hubProbes[src]
		destination := spokeProbes[src]
		if destination.ip == source.ip {
			var err error
			destination, err = distinctSpokeIP(ctx, spoke, destination, source.ip)
			Expect(err).NotTo(HaveOccurred())
			spokeProbes[src] = destination
		}
		By(fmt.Sprintf("pinging spoke/%s at %s", src, destination.ip))
		Eventually(func() error {
			return hub.ping(ctx, source.namespace, source.name, destination.ip, 1, 2)
		}, *e2eTimeout, 5*time.Second).Should(Succeed(), "same-subnet EVPN tunnel did not pass traffic")
	})

	It("reports cross-subnet spoke routing pending OKEP-6607", func(ctx context.Context) {
		src := sharedSubnet(domain, hubProbes, spokeProbes)
		Expect(src).NotTo(BeEmpty(), "no routable subnet has ready probes on both hub and spoke")
		source := hubProbes[src]
		checked := 0
		var knownFailures []string
		for _, subnet := range domain.Spec.Subnets {
			if subnet.Name == src || subnet.Type == andv1.SubnetTypeIsolated {
				continue
			}
			destination, found := spokeProbes[subnet.Name]
			if !found {
				continue
			}
			checked++
			err := hub.ping(ctx, source.namespace, source.name, destination.ip, 3, 5)
			if err != nil {
				Expect(isPingUnreachable(err)).To(BeTrue(), "hub/%s -> spoke/%s probe failed before reachability could be checked: %v", src, subnet.Name, err)
				knownFailures = append(knownFailures, fmt.Sprintf("hub/%s -> spoke/%s", src, subnet.Name))
			}
		}
		if checked == 0 {
			Skip("no cross-subnet spoke probe is scheduled")
		}
		if len(knownFailures) > 0 {
			Skip("OKEP-6607 pending for " + strings.Join(knownFailures, ", "))
		}
	})
})

func checkSubnet(ctx context.Context, cl *cluster, name string) {
	_, err := cl.core.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "%s namespace %s is missing", cl.name, name)
	cudn := &udnv1.ClusterUserDefinedNetwork{}
	Expect(cl.get(ctx, name, cudn)).To(Succeed(), "%s CUDN %s is missing", cl.name, name)
	Expect(conditionTrue(cudn.Status.Conditions, "NetworkCreated")).To(BeTrue(), "%s CUDN %s is not NetworkCreated", cl.name, name)
}

func sourceSubnet(domain *andv1.AdministrativeNetworkDomain, probes map[string]podRef) string {
	if domain == nil {
		return ""
	}
	for _, subnet := range domain.Spec.Subnets {
		if subnet.Type != andv1.SubnetTypeIsolated && probes[subnet.Name].ip != "" {
			return subnet.Name
		}
	}
	return ""
}

func sharedSubnet(domain *andv1.AdministrativeNetworkDomain, hubProbes, spokeProbes map[string]podRef) string {
	if domain == nil {
		return ""
	}
	for _, subnet := range domain.Spec.Subnets {
		if subnet.Type != andv1.SubnetTypeIsolated &&
			hubProbes[subnet.Name].ip != "" && spokeProbes[subnet.Name].ip != "" {
			return subnet.Name
		}
	}
	return ""
}

func distinctSpokeIP(ctx context.Context, spoke *cluster, old podRef, collision string) (podRef, error) {
	probe, err := spoke.createPod(ctx, old.namespace)
	if err != nil {
		return podRef{}, err
	}
	ip, err := spoke.waitPodIP(ctx, probe.namespace, probe.name)
	if err != nil {
		return podRef{}, err
	}
	if ip == collision {
		return podRef{}, fmt.Errorf("spoke probe IP %s still collides with hub source", ip)
	}
	probe.ip = ip
	uid := old.uid
	if err := spoke.core.CoreV1().Pods(old.namespace).Delete(ctx, old.name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil {
		return podRef{}, err
	}
	Eventually(func() bool {
		_, err := spoke.getPod(ctx, old.namespace, old.name)
		return apierrors.IsNotFound(err)
	}, *e2eTimeout, time.Second).Should(BeTrue(), "colliding spoke pod was not deleted")
	fmt.Printf("Waiting 30s for distinct spoke/%s EVPN route to converge\n", old.namespace)
	time.Sleep(30 * time.Second)
	return probe, nil
}
