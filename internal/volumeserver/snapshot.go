// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	"fmt"

	"github.com/ironcore-dev/ceph-provider/api"
	iri "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
)

func (s *Server) convertSnapshotToIRI(snapshot *api.Snapshot) (*iri.VolumeSnapshot, error) {
	metadata, err := api.GetObjectMetadataFromObjectID(snapshot.Metadata)
	if err != nil {
		return nil, fmt.Errorf("error getting iri metadata: %w", err)
	}

	state, err := s.getIriSnapshotState(snapshot.Status.State)
	if err != nil {
		return nil, fmt.Errorf("error getting iri state: %w", err)
	}

	volumeId := snapshot.Annotations[api.SourceVolumeIDAnnotation]
	if volumeId == "" {
		volumeId = snapshot.Spec.ImageRef
	}

	return &iri.VolumeSnapshot{
		Metadata: metadata,
		Spec: &iri.VolumeSnapshotSpec{
			VolumeId: volumeId,
		},
		Status: &iri.VolumeSnapshotStatus{
			State: state,
			Size:  int64(snapshot.Status.Size),
		},
	}, nil
}

func (s *Server) getIriSnapshotState(state api.SnapshotState) (iri.VolumeSnapshotState, error) {
	switch state {
	case api.SnapshotStateReady:
		return iri.VolumeSnapshotState_VOLUME_SNAPSHOT_READY, nil
	case api.SnapshotStatePending:
		return iri.VolumeSnapshotState_VOLUME_SNAPSHOT_PENDING, nil
	case api.SnapshotStateFailed:
		return iri.VolumeSnapshotState_VOLUME_SNAPSHOT_FAILED, nil
	default:
		return 0, fmt.Errorf("unknown volume snapshot state '%q'", state)
	}
}
