// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package api

const (
	LabelsAnnotation      = "ceph-provider.ironcore.dev/labels"
	AnnotationsAnnotation = "ceph-provider.ironcore.dev/annotations"
	ClassLabel            = "ceph-provider.ironcore.dev/class"
	ManagerLabel          = "ceph-provider.ironcore.dev/manager"
	BucketManager         = "ceph-bucket-provider"
	VolumeManager         = "ceph-volume-provider"

	// SourceVolumeIDAnnotation holds the ID of the IRI volume a volume
	// snapshot was taken from.
	SourceVolumeIDAnnotation = "ceph-provider.ironcore.dev/source-volume-id"

	MachineArchitectureLabel = "common.ironcore.dev/architecture"
)
