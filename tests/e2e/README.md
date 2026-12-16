# Multi-cluster E2E suite

The `e2e` build tag keeps this live-cluster Ginkgo suite out of `go test ./...`.
It connects to a hub and one spoke through separate kubeconfig files. The
clusters can be kind clusters or any other Kubernetes deployment that meets the
requirements below.

## Requirements

- Go as specified in the repository's `go.mod`, plus network access from the
  test runner to both Kubernetes API servers.
- Plexus installed on the hub with a Ready controller in `plexus-system` and a
  spoke kubeconfig Secret in that namespace. Pass the Secret name as
  `E2E_SPOKE_CLUSTER_NAME`.
- The OVN-Kubernetes backend and its CRDs installed on both clusters, with
  reachable node VTEP addresses across clusters. For the reference backend,
  configure FRR-K8s and BGP peering on both clusters. The suite expects Plexus
  to create an Accepted `VTEP/nd-vtep` on each cluster.
- Every AND subnet placed on the hub, and at least one non-Isolated subnet
  placed on both clusters. The suite requires a successful hub-to-spoke ping
  within that shared subnet. Include an Isolated subnet to exercise isolation,
  and another routable subnet to exercise the cross-subnet checks.
- Kubeconfig credentials that can read the controller pod and logs, spoke
  Secret, AND, namespaces, CUDNs, VTEPs, and RouteAdvertisements; create and
  delete pods in the AND subnet namespaces; and exec into hub probe pods.
  Cluster administrator kubeconfigs satisfy these requirements.
- Worker nodes able to pull `nicolaka/netshoot`, the probe pod image.

## Run against an existing hub and spoke

Use kubeconfigs for the two clusters, regardless of how they were provisioned:

```bash
make e2e-multi \
  E2E_HUB_KUBECONFIG=/path/to/hub.kubeconfig \
  E2E_SPOKE_KUBECONFIG=/path/to/spoke.kubeconfig \
  E2E_SPOKE_CLUSTER_NAME=my-spoke \
  E2E_AND=production
```

`E2E_AND` names the AND on the hub. If it is absent, the suite creates it with
`web` (`10.0.1.0/24`, Public), `app` (`10.0.10.0/24`, Private), and `db`
(`10.0.20.0/24`, Isolated). On other deployments, create an AND with suitable
CIDRs and cluster placement before running the suite, then pass its name with
`E2E_AND`. The suite keeps an AND it creates or reuses.

`E2E_TIMEOUT` sets resource and connectivity timeouts in seconds (default:
`180`). `E2E_CLEANUP` controls removal of probe pods created by this run
(default: `true`). The make target uses verbose Ginkgo output so skipped
OKEP-6607 checks include their reasons. To pass other Ginkgo flags, run
`go test -tags=e2e ./tests/e2e` directly with the equivalent test flags from
`make e2e-multi`.

## Run with local kind clusters

```bash
make kind-multi
make e2e-multi
make kind-delete
```

The kind deployment writes kubeconfigs to `~/plexus-hub.conf` and
`~/plexus-spoke-1.conf`, which are the suite defaults. The default spoke Secret
name is `plexus-spoke-1` and the default AND name is `production`.

## Results

The suite checks controller and child resource readiness, probe pod UDN IPs,
isolation, and same-subnet hub-to-spoke traffic. Cross-subnet pings that fail
with packet loss are reported as skipped specs pending OKEP-6607. Probe
execution errors and failed same-subnet traffic fail the suite.
