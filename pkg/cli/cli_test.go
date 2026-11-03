package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1beta1 "github.com/ovn-kubernetes/plexus/api/administrativenetworkdomain/v1beta1"
)

// fakeClientFn returns a clientFn that always hands back a fake client
// pre-populated with the given objects. No envtest, no kube-apiserver —
// instantaneous and useful for exercising the command RunE paths.
//
// Note: do NOT call WithStatusSubresource() here. Calling it (even with no
// args) enables the status-as-subresource gate, which strips Status from
// objects that are not explicitly listed. Since the CLI only reads status
// (via Get, never Status().Update()), we want the full object back.
func fakeClientFn(objs ...client.Object) func() (client.Client, error) {
	c := fake.NewClientBuilder().
		WithScheme(cliScheme).
		WithObjects(objs...).
		Build()
	return func() (client.Client, error) { return c, nil }
}

func errClientFn(msg string) func() (client.Client, error) {
	return func() (client.Client, error) {
		return nil, fmt.Errorf("%s", msg)
	}
}

// testAND returns a minimal AND with a fixed creation timestamp so
// describe tests don't have to parse relative time strings.
func testAND(name string, subnets ...v1beta1.Subnet) *v1beta1.AdministrativeNetworkDomain {
	return &v1beta1.AdministrativeNetworkDomain{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			ResourceVersion:   "1",
			CreationTimestamp: metav1.Now(),
		},
		Spec: v1beta1.AdministrativeNetworkDomainSpec{Subnets: subnets},
	}
}

func TestCLI(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "CLI Suite")
}

var _ = Describe("validate.go", func() {
	Describe("validateSubnetType", func() {
		It("accepts Public, Private, Isolated, and VPNOnly", func() {
			for _, t := range []string{"Public", "Private", "Isolated", "VPNOnly"} {
				st, err := validateSubnetType(t)
				Expect(err).NotTo(HaveOccurred(), t)
				Expect(string(st)).To(Equal(t))
			}
		})

		It("rejects an unknown type", func() {
			_, err := validateSubnetType("Foo")
			Expect(err).To(MatchError(ContainSubstring("invalid subnet type")))
		})
	})

	Describe("validateCIDRs", func() {
		It("requires at least one CIDR", func() {
			Expect(validateCIDRs(nil)).To(MatchError(ContainSubstring("at least one CIDR")))
		})

		It("rejects more than two CIDRs", func() {
			Expect(validateCIDRs([]string{"10.0.0.0/24", "10.0.1.0/24", "10.0.2.0/24"})).
				To(MatchError(ContainSubstring("at most two CIDRs")))
		})

		It("rejects an invalid CIDR", func() {
			Expect(validateCIDRs([]string{"not-a-cidr"})).To(MatchError(ContainSubstring("invalid CIDR")))
		})

		DescribeTable("validates network addresses and address families",
			func(cidrs []string, errorText string) {
				err := validateCIDRs(cidrs)
				if errorText == "" {
					Expect(err).NotTo(HaveOccurred())
				} else {
					Expect(err).To(MatchError(ContainSubstring(errorText)))
				}
			},
			Entry("IPv4 network", []string{"10.0.1.0/24"}, ""),
			Entry("dual stack", []string{"10.0.1.0/24", "fd00::/64"}, ""),
			Entry("IPv4 host bits", []string{"10.0.1.5/24"}, "use the network address"),
			Entry("IPv6 host bits", []string{"fd00::1/64"}, "use the network address"),
			Entry("two IPv4 networks", []string{"10.0.1.0/24", "10.0.2.0/24"}, "two IPv4"),
		)
	})

	DescribeTable("validateSubnetName",
		func(domain, subnet, errorText string) {
			err := validateSubnetName(domain, subnet)
			if errorText == "" {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring(errorText)))
			}
		},
		Entry("valid names", "production", "web", ""),
		Entry("invalid subnet characters", "production", "Bad_Name", "invalid subnet name"),
		Entry("empty subnet name", "production", "", "invalid subnet name"),
		Entry("combined name too long", strings.Repeat("a", 60), "web", "invalid combined AND and subnet name"),
		Entry("invalid domain characters", "has.dot", "web", "invalid combined AND and subnet name"),
	)

	Describe("toCIDRs / cidrStrings", func() {
		It("round-trips CIDR strings", func() {
			in := []string{"10.0.1.0/24", "fd00::/64"}
			cidrs := toCIDRs(in)
			Expect(cidrs).To(Equal([]v1beta1.CIDR{"10.0.1.0/24", "fd00::/64"}))
			Expect(cidrStrings(cidrs)).To(Equal("10.0.1.0/24,fd00::/64"))
		})
	})

	Describe("parseKeyValuePairs", func() {
		It("returns nil for an empty input", func() {
			m, err := parseKeyValuePairs(nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(m).To(BeNil())
		})

		It("parses key=value pairs", func() {
			m, err := parseKeyValuePairs([]string{"region=us-east", "zone=a"})
			Expect(err).NotTo(HaveOccurred())
			Expect(m).To(Equal(map[string]string{"region": "us-east", "zone": "a"}))
		})

		It("accepts a qualified key and an empty value", func() {
			m, err := parseKeyValuePairs([]string{"topology.kubernetes.io/zone=rack-a", "optional="})
			Expect(err).NotTo(HaveOccurred())
			Expect(m).To(Equal(map[string]string{
				"topology.kubernetes.io/zone": "rack-a",
				"optional":                    "",
			}))
		})

		It("rejects a pair without =", func() {
			_, err := parseKeyValuePairs([]string{"region"})
			Expect(err).To(MatchError(ContainSubstring("must be key=value")))
		})

		DescribeTable("rejects invalid Kubernetes labels",
			func(pair, errorText string) {
				_, err := parseKeyValuePairs([]string{pair})
				Expect(err).To(MatchError(ContainSubstring(errorText)))
			},
			Entry("invalid key", "bad/key/part=x", "invalid label key"),
			Entry("invalid value", "region=bad value", "invalid label value"),
		)
	})
})

var _ = Describe("describe.go helpers", func() {
	It("formats an empty availability zone (no selectors) as <none>", func() {
		Expect(formatAZ(v1beta1.AvailabilityZone{})).To(Equal("<none>"))
	})

	It("formats cluster and node selectors", func() {
		az := v1beta1.AvailabilityZone{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"region": "us-east"}},
			NodeSelector:    map[string]string{"topology.kubernetes.io/zone": "rack-a"},
		}
		got := formatAZ(az)
		Expect(got).To(ContainSubstring("cluster(region=us-east)"))
		Expect(got).To(ContainSubstring("node(topology.kubernetes.io/zone=rack-a)"))
	})

	It("formats cluster selector expressions", func() {
		az := v1beta1.AvailabilityZone{ClusterSelector: metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: "region", Operator: metav1.LabelSelectorOpIn, Values: []string{"east", "west"},
			}},
		}}
		Expect(formatAZ(az)).To(ContainSubstring("region In east,west"))
	})

	It("formats durations", func() {
		Expect(formatDuration(30 * time.Second)).To(Equal("30s"))
		Expect(formatDuration(5 * time.Minute)).To(Equal("5m"))
		Expect(formatDuration(3 * time.Hour)).To(Equal("3h"))
		Expect(formatDuration(48 * time.Hour)).To(Equal("2d"))
	})
})

var _ = Describe("root.go", func() {
	It("registers the documented subcommands", func() {
		cmd := NewRootCommand(fakeClientFn())
		names := map[string]bool{}
		for _, c := range cmd.Commands() {
			names[c.Name()] = true
		}
		Expect(names).To(HaveKey("create"))
		Expect(names).To(HaveKey("delete"))
		Expect(names).To(HaveKey("describe"))
		Expect(names).To(HaveKey("add-subnet"))
		Expect(names).To(HaveKey("delete-subnet"))
		Expect(names).To(HaveKey("version"))
	})

	It("passes the injected ClientFactory down to subcommands", func() {
		// Drives a subcommand through the root to prove the factory is wired
		// end to end, rather than each constructor being tested in isolation.
		clientFn := fakeClientFn()
		cmd := NewRootCommand(clientFn)
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"create", "root-wired", "web", "--cidr", "10.0.1.0/24"})
		Expect(cmd.Execute()).To(Succeed())

		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		and := &v1beta1.AdministrativeNetworkDomain{}
		Expect(c.Get(context.Background(), client.ObjectKey{Name: "root-wired"}, and)).To(Succeed(),
			"root command must use the injected factory, not DefaultClientFactory")
		Expect(and.Spec.Subnets).To(HaveLen(1))
		Expect(and.Spec.Subnets[0].Name).To(Equal("web"))
	})
})

var _ = Describe("version command", func() {
	It("prints a version line", func() {
		var buf bytes.Buffer
		cmd := newVersionCommand()
		cmd.SetOut(&buf)
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("plexus version"))
	})
})

var _ = Describe("create command", func() {
	It("creates an AND and prints confirmation", func() {
		var buf bytes.Buffer
		clientFn := fakeClientFn()
		cmd := newCreateCommand(clientFn)
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"my-network", "web", "--cidr", "10.0.1.0/24"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("administrativenetworkdomain/my-network created"))

		// Verify the AND was actually created
		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		and := &v1beta1.AdministrativeNetworkDomain{}
		Expect(c.Get(context.Background(), client.ObjectKey{Name: "my-network"}, and)).To(Succeed())
		Expect(and.Name).To(Equal("my-network"))
		Expect(and.Spec.Subnets).To(HaveLen(1))
		Expect(and.Spec.Subnets[0].Name).To(Equal("web"))
		Expect(and.Spec.Subnets[0].CIDRs).To(Equal([]v1beta1.CIDR{"10.0.1.0/24"}))
	})

	It("creates the first subnet with cluster and node selectors", func() {
		clientFn := fakeClientFn()
		cmd := newCreateCommand(clientFn)
		cmd.SetArgs([]string{"my-network", "web", "--cidr", "10.0.1.0/24",
			"--cluster-selector", "region=eu-west", "--node-selector", "topology.kubernetes.io/zone=rack-a"})
		Expect(cmd.Execute()).To(Succeed())

		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		and := &v1beta1.AdministrativeNetworkDomain{}
		Expect(c.Get(context.Background(), client.ObjectKey{Name: "my-network"}, and)).To(Succeed())
		Expect(and.Spec.Subnets).To(HaveLen(1))
		Expect(and.Spec.Subnets[0].AvailabilityZone).To(Equal(v1beta1.AvailabilityZone{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"region": "eu-west"}},
			NodeSelector:    map[string]string{"topology.kubernetes.io/zone": "rack-a"},
		}))
	})

	It("rejects --node-selector without --cluster-selector before touching the client", func() {
		cmd := newCreateCommand(errClientFn("should not be called"))
		cmd.SetArgs([]string{"my-network", "web", "--cidr", "10.0.1.0/24", "--node-selector", "zone=a"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("--cluster-selector is required")))
	})

	It("rejects an invalid cluster selector before touching the client", func() {
		cmd := newCreateCommand(errClientFn("should not be called"))
		cmd.SetArgs([]string{"my-network", "web", "--cidr", "10.0.1.0/24",
			"--cluster-selector", "bad/key/part=x"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("invalid --cluster-selector: invalid label key")))
	})

	It("returns an error when the client fails", func() {
		cmd := newCreateCommand(errClientFn("no kubeconfig"))
		cmd.SetArgs([]string{"my-network", "web", "--cidr", "10.0.1.0/24"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("no kubeconfig")))
	})
})

var _ = Describe("delete command", func() {
	It("deletes an AND with --yes and prints confirmation", func() {
		and := testAND("prod")
		var buf bytes.Buffer
		clientFn := fakeClientFn(and)
		cmd := newDeleteCommand(clientFn)
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"--yes", "prod"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("administrativenetworkdomain/prod deleted"))

		// Verify the AND was actually deleted
		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		deletedAND := &v1beta1.AdministrativeNetworkDomain{}
		err = c.Get(context.Background(), client.ObjectKey{Name: "prod"}, deletedAND)
		Expect(err).To(HaveOccurred(), "AND should have been deleted")
	})

	It("prompts for confirmation and deletes when the user answers y", func() {
		and := testAND("prod")
		var buf bytes.Buffer
		cmd := newDeleteCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetIn(strings.NewReader("y\n"))
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("Continue? [y/N]"))
		Expect(buf.String()).To(ContainSubstring("prod deleted"))
	})

	It("aborts when the user answers n", func() {
		and := testAND("prod")
		var buf bytes.Buffer
		cmd := newDeleteCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetIn(strings.NewReader("n\n"))
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("Aborted."))
		Expect(buf.String()).NotTo(ContainSubstring("deleted"))
	})

	It("returns an error when the client fails", func() {
		cmd := newDeleteCommand(errClientFn("no kubeconfig"))
		cmd.SetArgs([]string{"--yes", "prod"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("no kubeconfig")))
	})
})

var _ = Describe("describe command", func() {
	It("prints AND details with no subnets", func() {
		and := testAND("prod")
		var buf bytes.Buffer
		cmd := newDescribeCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(Succeed())
		out := buf.String()
		Expect(out).To(ContainSubstring("Name:"))
		Expect(out).To(ContainSubstring("prod"))
		Expect(out).To(ContainSubstring("Subnets:      0"))
	})

	It("prints the subnet table when subnets are present", func() {
		and := testAND("prod",
			v1beta1.Subnet{Name: "web", CIDRs: []v1beta1.CIDR{"10.0.1.0/24"}, Type: v1beta1.SubnetTypePublic},
		)
		var buf bytes.Buffer
		cmd := newDescribeCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(Succeed())
		out := buf.String()
		Expect(out).To(ContainSubstring("SUBNET"))
		Expect(out).To(ContainSubstring("web"))
		Expect(out).To(ContainSubstring("10.0.1.0/24"))
		Expect(out).To(ContainSubstring("Public"))
	})

	It("prints the status conditions table when conditions are present", func() {
		and := testAND("prod")
		and.Status.Conditions = []metav1.Condition{
			{
				Type:               "Ready",
				Status:             metav1.ConditionTrue,
				Reason:             "Reconciled",
				Message:            "all subnets reconciled",
				LastTransitionTime: metav1.Now(),
			},
		}
		var buf bytes.Buffer
		// Pass the object directly: the fake client stores it as-is including Status.
		cmd := newDescribeCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(Succeed())
		out := buf.String()
		Expect(out).To(ContainSubstring("Conditions:"))
		Expect(out).To(ContainSubstring("Ready"))
		Expect(out).To(ContainSubstring("Reconciled"))
	})

	It("returns an error for a non-existent AND", func() {
		cmd := newDescribeCommand(fakeClientFn())
		cmd.SetArgs([]string{"missing"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("missing")))
	})

	It("returns an error when the client fails", func() {
		cmd := newDescribeCommand(errClientFn("no kubeconfig"))
		cmd.SetArgs([]string{"prod"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("no kubeconfig")))
	})
})

var _ = Describe("add-subnet command", func() {
	It("adds a subnet and prints confirmation", func() {
		and := testAND("prod")
		var buf bytes.Buffer
		clientFn := fakeClientFn(and)
		cmd := newAddSubnetCommand(clientFn)
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.1.0/24", "--type", "Public"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("subnet/web added to administrativenetworkdomain/prod"))

		// Verify the subnet was actually added to the AND
		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		updated := &v1beta1.AdministrativeNetworkDomain{}
		Expect(c.Get(context.Background(), client.ObjectKey{Name: "prod"}, updated)).To(Succeed())
		Expect(updated.Spec.Subnets).To(HaveLen(1))
		Expect(updated.Spec.Subnets[0].Name).To(Equal("web"))
		Expect(string(updated.Spec.Subnets[0].Type)).To(Equal("Public"))
	})

	It("rejects an invalid CIDR before touching the client", func() {
		cmd := newAddSubnetCommand(errClientFn("should not be called"))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "not-a-cidr"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("invalid CIDR")))
	})

	It("rejects an invalid subnet type before touching the client", func() {
		cmd := newAddSubnetCommand(errClientFn("should not be called"))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.1.0/24", "--type", "Bad"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("invalid subnet type")))
	})

	It("rejects --node-selector without --cluster-selector", func() {
		and := testAND("prod")
		cmd := newAddSubnetCommand(fakeClientFn(and))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.1.0/24",
			"--node-selector", "zone=a"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("--cluster-selector is required")))
	})

	It("rejects an invalid node selector before touching the client", func() {
		cmd := newAddSubnetCommand(errClientFn("should not be called"))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.1.0/24",
			"--cluster-selector", "region=eu-west", "--node-selector", "zone=bad value"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("invalid --node-selector: invalid label value")))
	})

	It("returns an error when the AND does not exist", func() {
		cmd := newAddSubnetCommand(fakeClientFn())
		cmd.SetArgs([]string{"missing", "web", "--cidr", "10.0.1.0/24"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("missing")))
	})

	It("returns an error when the subnet already exists", func() {
		and := testAND("prod",
			v1beta1.Subnet{Name: "web", CIDRs: []v1beta1.CIDR{"10.0.1.0/24"}, Type: v1beta1.SubnetTypePublic},
		)
		cmd := newAddSubnetCommand(fakeClientFn(and))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.2.0/24"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("already exists")))
	})

	It("returns an error when the client fails", func() {
		cmd := newAddSubnetCommand(errClientFn("no kubeconfig"))
		cmd.SetArgs([]string{"prod", "web", "--cidr", "10.0.1.0/24"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("no kubeconfig")))
	})
})

var _ = Describe("delete-subnet command", func() {
	It("removes a subnet with --yes and prints confirmation", func() {
		and := testAND("prod",
			v1beta1.Subnet{Name: "web", CIDRs: []v1beta1.CIDR{"10.0.1.0/24"}, Type: v1beta1.SubnetTypePublic},
			v1beta1.Subnet{Name: "app", CIDRs: []v1beta1.CIDR{"10.0.2.0/24"}, Type: v1beta1.SubnetTypePrivate},
		)
		var buf bytes.Buffer
		clientFn := fakeClientFn(and)
		cmd := newDeleteSubnetCommand(clientFn)
		cmd.SetOut(&buf)
		cmd.SetArgs([]string{"--yes", "prod", "web"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("subnet/web deleted from administrativenetworkdomain/prod"))

		// Verify the subnet was actually deleted from the AND
		c, err := clientFn()
		Expect(err).NotTo(HaveOccurred())
		updated := &v1beta1.AdministrativeNetworkDomain{}
		Expect(c.Get(context.Background(), client.ObjectKey{Name: "prod"}, updated)).To(Succeed())
		Expect(updated.Spec.Subnets).To(HaveLen(1))
		Expect(updated.Spec.Subnets[0].Name).To(Equal("app"))
	})

	It("prompts for confirmation and deletes when the user answers y", func() {
		and := testAND("prod",
			v1beta1.Subnet{Name: "web", CIDRs: []v1beta1.CIDR{"10.0.1.0/24"}, Type: v1beta1.SubnetTypePublic},
			v1beta1.Subnet{Name: "app", CIDRs: []v1beta1.CIDR{"10.0.2.0/24"}, Type: v1beta1.SubnetTypePrivate},
		)
		var buf bytes.Buffer
		cmd := newDeleteSubnetCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetIn(strings.NewReader("y\n"))
		cmd.SetArgs([]string{"prod", "web"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("Continue? [y/N]"))
		Expect(buf.String()).To(ContainSubstring("web deleted from"))
	})

	It("aborts when the user answers n", func() {
		and := testAND("prod",
			v1beta1.Subnet{Name: "web", CIDRs: []v1beta1.CIDR{"10.0.1.0/24"}, Type: v1beta1.SubnetTypePublic},
		)
		var buf bytes.Buffer
		cmd := newDeleteSubnetCommand(fakeClientFn(and))
		cmd.SetOut(&buf)
		cmd.SetIn(strings.NewReader("n\n"))
		cmd.SetArgs([]string{"prod", "web"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("Aborted."))
	})

	It("returns an error when the subnet is not found", func() {
		and := testAND("prod")
		cmd := newDeleteSubnetCommand(fakeClientFn(and))
		cmd.SetArgs([]string{"--yes", "prod", "nonexistent"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("not found")))
	})

	It("returns an error when the AND is not found", func() {
		cmd := newDeleteSubnetCommand(fakeClientFn())
		cmd.SetArgs([]string{"--yes", "missing", "web"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("missing")))
	})

	It("returns an error when the client fails", func() {
		cmd := newDeleteSubnetCommand(errClientFn("no kubeconfig"))
		cmd.SetArgs([]string{"--yes", "prod", "web"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("no kubeconfig")))
	})
})
