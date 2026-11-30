// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package ceph

import "testing"

func TestGetKeyFromKeyring(t *testing.T) {
	key, err := GetKeyFromKeyring("./test.key")
	if err != nil {
		t.Fail()
	}

	if key != "TESTw48ExAAzbCAVAJn3kGVG3HHg0ahDQ==" {
		t.Fail()
	}
}
