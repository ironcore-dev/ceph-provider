// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package oci

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote/auth"
)

var _ = Describe("Platform", func() {
	It("should return nil for an empty architecture", func() {
		Expect(Platform("")).To(BeNil())
	})

	It("should return a linux platform for the given architecture", func() {
		Expect(Platform("amd64")).To(Equal(&ocispec.Platform{OS: "linux", Architecture: "amd64"}))
	})
})

var _ = Describe("NewRepository", func() {
	It("should create a repository with an authenticating client", func() {
		GinkgoT().Setenv("DOCKER_CONFIG", GinkgoT().TempDir())

		repo, err := NewRepository("example.org/os-image:latest")
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Client).To(BeAssignableToTypeOf(&auth.Client{}))
		Expect(repo.Client.(*auth.Client).Credential).NotTo(BeNil())
	})

	It("should fail for an invalid reference", func() {
		_, err := NewRepository("not a reference")
		Expect(err).To(HaveOccurred())
	})
})
