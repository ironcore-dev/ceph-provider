// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

// Package oci provides helpers to access OCI registries with ORAS.
package oci

import (
	"fmt"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// NewRepository creates a remote repository for the given reference that
// authenticates with the credentials from the default Docker configuration.
// This is the same credential lookup that ironcore-image's
// remote.DockerRegistry() uses, so resolving and pulling an image use the
// same credentials.
func NewRepository(reference string) (*remote.Repository, error) {
	repo, err := remote.NewRepository(reference)
	if err != nil {
		return nil, fmt.Errorf("failed to create remote repository: %w", err)
	}

	credStore, err := credentials.NewStoreFromDocker(credentials.StoreOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to create docker credential store: %w", err)
	}

	repo.Client = &auth.Client{
		Client:     retry.DefaultClient,
		Cache:      auth.NewCache(),
		Credential: credentials.Credential(credStore),
	}
	return repo, nil
}

// Platform returns the linux platform for the given architecture, or nil if
// the architecture is empty, so that no platform filtering takes place.
func Platform(arch string) *ocispec.Platform {
	if arch == "" {
		return nil
	}
	return &ocispec.Platform{OS: "linux", Architecture: arch}
}
