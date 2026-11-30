// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVolumeserver(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Volumeserver Suite")
}
