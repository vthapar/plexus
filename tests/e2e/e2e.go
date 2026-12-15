//go:build e2e

// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"flag"
	"os"
	"path/filepath"
	"time"
)

var (
	hubKubeconfig   = flag.String("hub-kubeconfig", filepath.Join(homeDir(), "plexus-hub.conf"), "hub kubeconfig")
	spokeKubeconfig = flag.String("spoke-kubeconfig", filepath.Join(homeDir(), "plexus-spoke-1.conf"), "spoke kubeconfig")
	spokeName       = flag.String("spoke-cluster-name", "plexus-spoke-1", "spoke Secret name")
	andName         = flag.String("and", "production", "AdministrativeNetworkDomain name")
	e2eTimeout      = flag.Duration("e2e-timeout", 120*time.Second, "resource and connectivity timeout")
	cleanup         = flag.Bool("cleanup", true, "remove E2E probe pods after the suite")
)

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}
