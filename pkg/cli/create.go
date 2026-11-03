package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1beta1 "github.com/ovn-kubernetes/plexus/api/administrativenetworkdomain/v1beta1"
)

func newCreateCommand(clientFn ClientFactory) *cobra.Command {
	var cidrs []string
	var subnetType string
	var clusterSelector []string
	var nodeSelector []string

	cmd := &cobra.Command{
		Use:   "create <name> <subnet-name> --cidr <cidr>",
		Short: "Create an AdministrativeNetworkDomain",
		Long: `Create an AdministrativeNetworkDomain with its first subnet.
Use 'plexus add-subnet' to add more subnets after creation.

Examples:
  plexus create production web --cidr 10.0.1.0/24 --type Public
  plexus create staging app --cidr 10.0.10.0/24
  plexus create regional zoned --cidr 10.0.4.0/24 --cluster-selector region=eu-west --node-selector topology.kubernetes.io/zone=rack-a`,
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateSubnetName(args[0], args[1]); err != nil {
				return err
			}
			if err := validateCIDRs(cidrs); err != nil {
				return err
			}
			st, err := validateSubnetType(subnetType)
			if err != nil {
				return err
			}
			az, err := parseAvailabilityZone(clusterSelector, nodeSelector)
			if err != nil {
				return err
			}

			c, err := clientFn()
			if err != nil {
				return err
			}

			and := &v1beta1.AdministrativeNetworkDomain{
				ObjectMeta: metav1.ObjectMeta{
					Name: args[0],
				},
				Spec: v1beta1.AdministrativeNetworkDomainSpec{
					Subnets: []v1beta1.Subnet{{Name: args[1], CIDRs: toCIDRs(cidrs), Type: st, AvailabilityZone: az}},
				},
			}

			if err := c.Create(context.TODO(), and); err != nil {
				return fmt.Errorf("creating AND %q: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "administrativenetworkdomain/%s created\n", args[0])
			return err
		},
	}
	cmd.Flags().StringSliceVar(&cidrs, "cidr", nil, "CIDR for the first subnet (required, repeatable for dual-stack)")
	cmd.Flags().StringVar(&subnetType, "type", "Private", "Subnet type: Public, Private, Isolated, VPNOnly")
	cmd.Flags().StringSliceVar(&clusterSelector, "cluster-selector", nil, "Cluster selector labels as key=value (repeatable)")
	cmd.Flags().StringSliceVar(&nodeSelector, "node-selector", nil, "Node selector labels as key=value (repeatable)")
	_ = cmd.MarkFlagRequired("cidr")
	return cmd
}
