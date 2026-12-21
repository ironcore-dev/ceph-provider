// SPDX-FileCopyrightText: SAP SE or an SAP affiliate company and IronCore contributors
// SPDX-License-Identifier: Apache-2.0

package migration

import (
	"context"
	"fmt"
	"maps"
	"slices"

	apiv2 "github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/migration/legacy"
	"github.com/ironcore-dev/ceph-provider/internal/oci"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	"github.com/opencontainers/go-digest"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/registry"
)

// migratedAnnotation marks a legacy object as migrated. The marker is
// written back onto the legacy object itself: the legacy omaps are a static
// snapshot of the v1 world and must not be treated as a source of truth again
// after an object was migrated, otherwise objects deleted or modified in v2
// would be resurrected or overwritten from stale v1 data on the next start.
const migratedAnnotation = "ceph-provider.ironcore.dev/migrated"

// isMigrated reports whether the legacy object has already been handled by a
// previous migration run.
func isMigrated(metadata apiutils.Metadata) bool {
	_, ok := metadata.Annotations[migratedAnnotation]
	return ok
}

// markMigrated marks the legacy object as migrated by adding the
// migratedAnnotation to it.
func markMigrated[E apiutils.Object](ctx context.Context, s store.Store[E], obj E) error {
	annotations := maps.Clone(obj.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[migratedAnnotation] = "true"
	obj.SetAnnotations(annotations)
	if _, err := s.Update(ctx, obj); err != nil {
		return fmt.Errorf("failed to mark %s as migrated: %w", obj.GetID(), err)
	}
	return nil
}

// osImageIDFromLegacySnapshotID extracts the v2 OS image id from a legacy
// snapshot id. OS image snapshots in the legacy provider are named by the full
// digest string (e.g. "sha256:abc...") of the OCI manifest they were populated
// from, while v2 OS images use digest.Encoded() (e.g. "abc...").
func osImageIDFromLegacySnapshotID(id string) (string, error) {
	d, err := digest.Parse(id)
	if err != nil {
		return "", fmt.Errorf("failed to parse legacy snapshot id %q as digest: %w", id, err)
	}
	return d.Encoded(), nil
}

// resolveOSImageReference resolves an OCI image reference (which may carry a
// tag) to a digest and returns the OS image id together with the digest locked
// reference in the form locator@digest.
func resolveOSImageReference(ctx context.Context, reference string, arch *string) (osImageID string, lockedReference string, err error) {
	imageRef, err := registry.ParseReference(reference)
	if err != nil {
		return "", "", fmt.Errorf("failed to parse image reference: %w", err)
	}

	repo, err := oci.NewRepository(imageRef.String())
	if err != nil {
		return "", "", fmt.Errorf("failed to create remote image repository: %w", err)
	}

	var architecture string
	if arch != nil {
		architecture = *arch
	}

	desc, err := oras.Resolve(ctx, repo, imageRef.Reference, oras.ResolveOptions{
		TargetPlatform: oci.Platform(architecture),
	})
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve image reference: %w", err)
	}

	imageRef.Reference = desc.Digest.String()
	return desc.Digest.Encoded(), imageRef.String(), nil
}

// deletionState determines whether a legacy object is being deleted and
// whether its deletion has already completed. An object with DeletedAt set but
// without its finalizer has completed deletion (only the store entry
// remained) and is skipped by the migration.
func deletionState(metadata apiutils.Metadata, legacyFinalizer string) (deleted, done bool) {
	if metadata.DeletedAt == nil {
		return false, false
	}
	if slices.Contains(metadata.Finalizers, legacyFinalizer) {
		return true, false
	}
	return true, true
}

// convertedMetadata copies legacy metadata for a migrated object, adding the
// extra annotations and replacing the finalizers with the given v2 ones.
func convertedMetadata(src apiutils.Metadata, deleted bool, extraAnnotations map[string]string, finalizers ...string) apiutils.Metadata {
	metadata := apiutils.Metadata{
		ID:          src.ID,
		Annotations: maps.Clone(src.Annotations),
		Labels:      maps.Clone(src.Labels),
		CreatedAt:   src.CreatedAt,
		Generation:  src.Generation,
		Finalizers:  finalizers,
	}
	if deleted {
		metadata.DeletedAt = src.DeletedAt
	}
	if len(extraAnnotations) > 0 {
		if metadata.Annotations == nil {
			metadata.Annotations = make(map[string]string, len(extraAnnotations))
		}
		maps.Copy(metadata.Annotations, extraAnnotations)
	}
	return metadata
}

// apiutilsMetadata builds fresh metadata for objects without a direct legacy
// counterpart (e.g. an OS image derived from an unresolved image reference).
func apiutilsMetadata(id string, finalizers ...string) apiutils.Metadata {
	return apiutils.Metadata{
		ID:         id,
		Finalizers: finalizers,
	}
}

// convertedLimits converts legacy limits. Both types are
// map[<string-type>]int64 with identical keys.
func convertedLimits(limits legacy.Limits) apiv2.Limits {
	if limits == nil {
		return nil
	}
	converted := make(apiv2.Limits, len(limits))
	for limitType, value := range limits {
		converted[apiv2.LimitType(limitType)] = value
	}
	return converted
}

// convertedEncryptionSpec converts a legacy encryption spec to the v2 volume
// encryption spec. A nil legacy spec means no encryption.
func convertedEncryptionSpec(encryption *legacy.EncryptionSpec) apiv2.VolumeEncryptionSpec {
	if encryption == nil {
		return apiv2.VolumeEncryptionSpec{Type: apiv2.VolumeEncryptionTypeUnencrypted}
	}
	return apiv2.VolumeEncryptionSpec{
		Type:                apiv2.VolumeEncryptionType(encryption.Type),
		EncryptedPassphrase: encryption.EncryptedPassphrase,
	}
}

// convertedImageEncryptionSpec converts a legacy encryption spec to the v2
// image encryption spec.
func convertedImageEncryptionSpec(encryption *legacy.EncryptionSpec) apiv2.EncryptionSpec {
	if encryption == nil {
		return apiv2.EncryptionSpec{Type: apiv2.EncryptionTypeUnencrypted}
	}
	return apiv2.EncryptionSpec{
		Type:                apiv2.EncryptionType(encryption.Type),
		EncryptedPassphrase: encryption.EncryptedPassphrase,
	}
}

// convertedSnapshotState maps a legacy snapshot state to the v2 snapshot
// states. The legacy intermediate state Populated (rootfs written, RBD
// snapshot not yet created) maps to Pending; the v2 controllers then create
// the missing RBD snapshot.
func convertedSnapshotState(state legacy.SnapshotState) apiv2.SnapshotState {
	switch state {
	case legacy.SnapshotStateReady:
		return apiv2.SnapshotStateReady
	case legacy.SnapshotStateFailed:
		return apiv2.SnapshotStateFailed
	default:
		return apiv2.SnapshotStatePending
	}
}

// snapshotSize converts the legacy snapshot size (int64) to uint64.
func snapshotSize(snap *legacy.Snapshot) (uint64, error) {
	if snap.Status.Size < 0 {
		return 0, fmt.Errorf("snapshot %s has negative size %d", snap.ID, snap.Status.Size)
	}
	return uint64(snap.Status.Size), nil
}

// convertedImageStatus converts the status of a legacy image to the v2 image
// status. Access credentials and encryption status are only carried over for
// images that became available; pending images are (re-)converged by the v2
// controllers.
func convertedImageStatus(img *legacy.Image, available bool) apiv2.ImageStatus {
	// Keep HeaderSet even if the image isn't available: the RBD image is
	// already formatted, so the image controller must neither format it again
	// nor flatten it without loading its encryption.
	var encryption apiv2.EncryptionState
	if img.Status.Encryption == legacy.EncryptionStateHeaderSet {
		encryption = apiv2.EncryptionStateHeaderSet
	}

	if !available {
		return apiv2.ImageStatus{State: apiv2.ImageStatePending, Encryption: encryption}
	}

	status := apiv2.ImageStatus{
		State:      apiv2.ImageStateAvailable,
		Size:       img.Status.Size,
		Encryption: encryption,
	}
	if access := img.Status.Access; access != nil {
		status.Access = &apiv2.ImageAccess{
			Monitors: access.Monitors,
			Handle:   access.Handle,
			User:     access.User,
			UserKey:  access.UserKey,
		}
	}
	return status
}

// convertedVolumeStatus converts the status of a legacy image to the v2 volume
// status, mirroring what the v2 volume controller derives from the image.
func convertedVolumeStatus(img *legacy.Image, available bool) apiv2.VolumeStatus {
	if !available {
		return apiv2.VolumeStatus{State: apiv2.VolumeStatePending}
	}

	status := apiv2.VolumeStatus{
		State: apiv2.VolumeStateAvailable,
		Size:  img.Status.Size,
	}
	if img.Status.Encryption == legacy.EncryptionStateHeaderSet {
		status.VolumeEncryption = apiv2.VolumeEncryptionStateHeaderSet
	}
	if access := img.Status.Access; access != nil {
		status.Access = &apiv2.VolumeAccess{
			Monitors: access.Monitors,
			Handle:   access.Handle,
			WWN:      img.Spec.WWN,
			User:     access.User,
			UserKey:  access.UserKey,
		}
	}
	return status
}
