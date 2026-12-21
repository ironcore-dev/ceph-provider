// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	iri "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
)

// fakeVolumeClassRegistry is a static VolumeClassRegistry.
type fakeVolumeClassRegistry map[string]*iri.VolumeClass

func (r fakeVolumeClassRegistry) Get(name string) (*iri.VolumeClass, bool) {
	class, ok := r[name]
	return class, ok
}

func (r fakeVolumeClassRegistry) List() []*iri.VolumeClass {
	classes := make([]*iri.VolumeClass, 0, len(r))
	for _, class := range r {
		classes = append(classes, class)
	}
	return classes
}
