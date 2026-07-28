// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

// Package testutils provides helpers for unit tests.
package testutils

import (
	"context"
	"reflect"

	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/storeutils/host"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

// NewStore returns a host store in a temporary directory that is removed when
// the current Ginkgo spec ends. It must be called from within a spec or a
// setup node such as BeforeEach.
func NewStore[E apiutils.Object]() *host.Store[E] {
	ginkgo.GinkgoHelper()

	s, err := host.NewStore(host.Options[E]{
		Dir: ginkgo.GinkgoT().TempDir(),
		NewFunc: func() E {
			return reflect.New(reflect.TypeFor[E]().Elem()).Interface().(E)
		},
	})
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return s
}

// Len returns the number of objects in the given store.
func Len[E apiutils.Object](s *host.Store[E]) int {
	ginkgo.GinkgoHelper()

	objs, err := s.List(context.Background())
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return len(objs)
}
