// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package strategy

import (
	"crypto/rand"

	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ironcore/iri/common/idgen"
)

var VolumeStrategy = volumeStrategy{}

type volumeStrategy struct{}

func (volumeStrategy) PrepareForCreate(obj *api.Volume) {
	if obj.Status.State == "" {
		obj.Status = api.VolumeStatus{State: api.VolumeStatePending}
	}
}

var ImageStrategy = imageStrategy{
	WWNGen: idgen.NewIDGen(rand.Reader, 16),
}

type imageStrategy struct {
	WWNGen idgen.IDGen
}

func (i imageStrategy) PrepareForCreate(obj *api.Image) {
	if obj.Status.State == "" {
		obj.Status = api.ImageStatus{State: api.ImageStatePending}
	}

	if obj.Spec.WWN == "" {
		obj.Spec.WWN = i.WWNGen.Generate()
	}

	if obj.Spec.RBDName == "" {
		obj.Spec.RBDName = obj.ID
	}
}

var SnapshotStrategy = snapshotStrategy{}

type snapshotStrategy struct{}

func (snapshotStrategy) PrepareForCreate(obj *api.Snapshot) {
	if obj.Status.State == "" {
		obj.Status = api.SnapshotStatus{State: api.SnapshotStatePending}
	}

	if obj.Spec.RBDName == "" {
		obj.Spec.RBDName = obj.ID
	}
}

var OSImageStrategy = osImageStrategy{}

type osImageStrategy struct{}

func (osImageStrategy) PrepareForCreate(obj *api.OSImage) {
	if obj.Status.State == "" {
		obj.Status = api.OSImageStatus{State: api.OSImageStatePending}
	}
}
