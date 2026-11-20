// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package api

import (
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
)

const (
	SnapshotSpecImageRefField = "spec.imageRef"
)

func SetupSnapshotSpecImageRefFieldIndexer(snapshot *Snapshot) string {
	return snapshot.Spec.ImageRef
}

type Snapshot struct {
	apiutils.Metadata `json:"metadata,omitempty"`

	Spec   SnapshotSpec   `json:"spec"`
	Status SnapshotStatus `json:"status"`
}

type SnapshotProtection string

const (
	SnapshotProtectionNone      SnapshotProtection = "none"
	SnapshotProtectionProtected SnapshotProtection = "protected"
)

type SnapshotSpec struct {
	RBDName    string             `json:"rbdName"`
	ImageRef   string             `json:"imageRef"`
	Protection SnapshotProtection `json:"protection"`
}

type SnapshotState string

const (
	SnapshotStatePending SnapshotState = "Pending"
	SnapshotStateReady   SnapshotState = "Ready"
	SnapshotStateFailed  SnapshotState = "Failed"
)

type SnapshotStatus struct {
	State SnapshotState `json:"state"`
	Size  uint64        `json:"size"`
}

func RBDSnapshotName(snapshot *Snapshot) string {
	return snapshot.Spec.RBDName
}
