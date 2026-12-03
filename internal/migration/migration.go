// SPDX-FileCopyrightText: SAP SE or an SAP affiliate company and IronCore contributors
// SPDX-License-Identifier: Apache-2.0

// Package migration migrates data created by the legacy (v1) volume provider
// into the v2 data model. All steps are idempotent: existing v2 objects are
// never overwritten, and each handled legacy object is marked with a
// migration annotation on the legacy object itself, so an interrupted
// migration can be re-run and objects deleted or modified in v2 are never
// re-created or overwritten from stale v1 data on later runs.
package migration

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	apiv2 "github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/migration/legacy"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	"github.com/opencontainers/go-digest"
	"oras.land/oras-go/v2/registry"
)

const (
	// legacyImageRBDIDPrefix is the RBD image name prefix used by the v1 image
	// controller for volume images.
	legacyImageRBDIDPrefix = "img_"
	// legacySnapshotRBDIDPrefix is the RBD image name prefix used by the v1
	// snapshot controller for base images populated from an IronCore OS image.
	legacySnapshotRBDIDPrefix = "snap_"
	// legacyImageSnapshotName is the RBD snapshot name created on base images
	// populated from an IronCore OS image.
	legacyImageSnapshotName = "v1"
)

// v2 finalizer names. These mirror the (unexported) finalizer constants of the
// v2 controllers.
const (
	volumeFinalizer   = "volume"
	imageFinalizer    = "image"
	snapshotFinalizer = "snapshot"
	osImageFinalizer  = "os-image"
)

// legacy finalizer names as set by the v1 controllers. An object with
// DeletedAt set but without its finalizer has completed deletion and is skipped.
const (
	legacyImageFinalizer    = "image"
	legacySnapshotFinalizer = "snapshot"
)

// Migrator migrates legacy v1 data to the v2 data model.
type Migrator struct {
	log logr.Logger

	// osImageResolver resolves an OCI image reference to a digest. It is only
	// used for legacy OS volume images without a migrated snapshot chain.
	osImageResolver osImageResolverFunc

	legacyImages    store.Store[*legacy.Image]
	legacySnapshots store.Store[*legacy.Snapshot]

	volumes   store.Store[*apiv2.Volume]
	images    store.Store[*apiv2.Image]
	snapshots store.Store[*apiv2.Snapshot]
	osImages  store.Store[*apiv2.OSImage]
}

func NewMigrator(
	log logr.Logger,
	legacyImages store.Store[*legacy.Image],
	legacySnapshots store.Store[*legacy.Snapshot],
	volumes store.Store[*apiv2.Volume],
	images store.Store[*apiv2.Image],
	snapshots store.Store[*apiv2.Snapshot],
	osImages store.Store[*apiv2.OSImage],
) (*Migrator, error) {
	if legacyImages == nil {
		return nil, fmt.Errorf("must specify legacy image store")
	}
	if legacySnapshots == nil {
		return nil, fmt.Errorf("must specify legacy snapshot store")
	}
	if volumes == nil {
		return nil, fmt.Errorf("must specify volume store")
	}
	if images == nil {
		return nil, fmt.Errorf("must specify image store")
	}
	if snapshots == nil {
		return nil, fmt.Errorf("must specify snapshot store")
	}
	if osImages == nil {
		return nil, fmt.Errorf("must specify os image store")
	}
	return &Migrator{
		log:             log,
		osImageResolver: resolveOSImageReference,
		legacyImages:    legacyImages,
		legacySnapshots: legacySnapshots,
		volumes:         volumes,
		images:          images,
		snapshots:       snapshots,
		osImages:        osImages,
	}, nil
}

// osImageResolverFunc resolves an OCI image reference (which may carry a tag)
// to the OS image id (digest.Encoded()) and the digest locked reference.
type osImageResolverFunc func(ctx context.Context, reference string, arch *string) (osImageID string, lockedReference string, err error)

// snapshotMigration tracks which legacy snapshots have been migrated and how
// legacy references map to new OS image ids.
type snapshotMigration struct {
	// volumeSnapshots contains the ids of migrated legacy volume snapshots
	// (including snapshots migrated as deleted).
	volumeSnapshots map[string]bool
	// volumeSnapshotParents maps migrated legacy volume snapshots to the id of
	// their parent volume image.
	volumeSnapshotParents map[string]string
	// osImages maps a legacy snapshot id (full digest, e.g. "sha256:...") to
	// the id of the migrated v2 OS image.
	osImages map[string]string
	// failed contains ids of legacy snapshots whose migration failed. Images
	// referencing those are skipped so a re-run can retry them.
	failed map[string]bool
}

func (m *Migrator) Run(ctx context.Context) error {
	log := m.log

	legacyImages, err := m.legacyImages.List(ctx)
	if err != nil {
		return fmt.Errorf("failed to list legacy images: %w", err)
	}
	legacySnapshots, err := m.legacySnapshots.List(ctx)
	if err != nil {
		return fmt.Errorf("failed to list legacy snapshots: %w", err)
	}
	log.Info("Starting migration", "legacyImages", len(legacyImages), "legacySnapshots", len(legacySnapshots))

	snapshotsByID := make(map[string]*legacy.Snapshot, len(legacySnapshots))
	for _, snap := range legacySnapshots {
		snapshotsByID[snap.ID] = snap
	}

	snapMigration := &snapshotMigration{
		volumeSnapshots:       make(map[string]bool),
		volumeSnapshotParents: make(map[string]string),
		osImages:              make(map[string]string),
		failed:                make(map[string]bool),
	}

	var errs []error

	// Phase 1: Migrate OS images from legacy snapshots populated from an
	// IronCore image.
	for _, snap := range legacySnapshots {
		if snap.Source.IronCoreImage == "" {
			continue
		}
		if isMigrated(snap.Metadata) {
			log.V(1).Info("Legacy snapshot already migrated, skipping", "legacySnapshotId", snap.ID)
			if _, done := deletionState(snap.Metadata, legacySnapshotFinalizer); !done {
				if osImageID, err := osImageIDFromLegacySnapshotID(snap.ID); err == nil {
					snapMigration.osImages[snap.ID] = osImageID
				}
			}
			continue
		}
		osImageID, err := m.migrateOSImage(ctx, snap)
		if err == nil {
			err = markMigrated(ctx, m.legacySnapshots, snap)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to migrate OS image from snapshot %s: %w", snap.ID, err))
			snapMigration.failed[snap.ID] = true
			continue
		}
		if osImageID != "" {
			snapMigration.osImages[snap.ID] = osImageID
		}
	}

	// Phase 2: Migrate volume snapshots.
	for _, snap := range legacySnapshots {
		if snap.Source.VolumeImageID == "" {
			continue
		}
		if isMigrated(snap.Metadata) {
			log.V(1).Info("Legacy snapshot already migrated, skipping", "legacySnapshotId", snap.ID)
			if _, done := deletionState(snap.Metadata, legacySnapshotFinalizer); !done {
				snapMigration.volumeSnapshots[snap.ID] = true
				snapMigration.volumeSnapshotParents[snap.ID] = snap.Source.VolumeImageID
			}
			continue
		}
		exists, err := m.migrateVolumeSnapshot(ctx, snap)
		if err == nil {
			err = markMigrated(ctx, m.legacySnapshots, snap)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to migrate volume snapshot %s: %w", snap.ID, err))
			snapMigration.failed[snap.ID] = true
			continue
		}
		if exists {
			snapMigration.volumeSnapshots[snap.ID] = true
			snapMigration.volumeSnapshotParents[snap.ID] = snap.Source.VolumeImageID
		}
	}

	// Phase 3: Migrate volumes and their images.
	for _, img := range legacyImages {
		if isMigrated(img.Metadata) {
			log.V(1).Info("Legacy image already migrated, skipping", "legacyImageId", img.ID)
			continue
		}
		err := m.migrateVolume(ctx, img, snapshotsByID, snapMigration)
		if err == nil {
			err = markMigrated(ctx, m.legacyImages, img)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to migrate image %s: %w", img.ID, err))
		}
	}

	// Phase 4: Add the finalizer that blocks parent image deletion until the
	// snapshot has been deleted. This also repairs a finalizer whose write
	// failed in a previous run. The v2 snapshot is checked first: if it was
	// deleted in v2 in the meantime, the v2 snapshot controller has already
	// released the parent image and the finalizer must not be added again.
	for snapshotID, imageID := range snapMigration.volumeSnapshotParents {
		snapshot, err := m.snapshots.Get(ctx, snapshotID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				log.V(1).Info("Snapshot not found, skipping parent image finalizer", "snapshotId", snapshotID, "imageId", imageID)
				continue
			}
			errs = append(errs, fmt.Errorf("failed to get snapshot %s: %w", snapshotID, err))
			continue
		}
		if snapshot.DeletedAt != nil {
			log.V(1).Info("Snapshot is being deleted, skipping parent image finalizer", "snapshotId", snapshotID, "imageId", imageID)
			continue
		}
		if snapshot.Spec.ImageRef != imageID {
			log.V(1).Info("Snapshot no longer references parent image, skipping parent image finalizer", "snapshotId", snapshotID, "imageId", imageID, "imageRef", snapshot.Spec.ImageRef)
			continue
		}
		if _, err := ensureFinalizer(ctx, m.images, imageID, snapshotParentImageFinalizer(snapshotID)); err != nil {
			errs = append(errs, fmt.Errorf("failed to add finalizer for snapshot %s to parent image %s: %w", snapshotID, imageID, err))
		}
	}

	err = errors.Join(errs...)
	log.Info("Migration finished", "legacyImages", len(legacyImages), "legacySnapshots", len(legacySnapshots), "errors", len(errs))
	return err
}

// migrateOSImage migrates a legacy snapshot populated from an IronCore image
// to a v2 OS image. If the legacy snapshot was populated, the full object
// chain (OS image, base image, snapshot) is created and adopts the existing
// RBD base image by name. Otherwise only the OS image object is created and
// the v2 controllers create the remaining objects and RBD data. It returns the
// id of the OS image (digest.Encoded() of the legacy snapshot id).
func (m *Migrator) migrateOSImage(ctx context.Context, snap *legacy.Snapshot) (string, error) {
	deleted, done := deletionState(snap.Metadata, legacySnapshotFinalizer)
	if done {
		m.log.V(1).Info("Legacy snapshot fully deleted, skipping", "legacySnapshotId", snap.ID)
		return "", nil
	}

	osImageID, err := osImageIDFromLegacySnapshotID(snap.ID)
	if err != nil {
		return "", err
	}

	log := m.log.WithValues("legacySnapshotId", snap.ID, "osImageId", osImageID)

	populated := snap.Status.State == legacy.SnapshotStateReady ||
		snap.Status.State == legacy.SnapshotStatePopulated

	size, err := snapshotSize(snap)
	if err != nil {
		return "", err
	}

	osImageMetadata := convertedMetadata(snap.Metadata, deleted, nil, osImageFinalizer)
	osImageMetadata.ID = osImageID
	osImage := &apiv2.OSImage{
		Metadata: osImageMetadata,
		Spec: apiv2.OSImageSpec{
			Source: apiv2.OSImageSource{Reference: snap.Source.IronCoreImage},
		},
	}
	if populated {
		osImage.Status = apiv2.OSImageStatus{
			State: apiv2.OSImageStateAvailable,
			Size:  size,
		}
	}

	created, err := createIfMissing(ctx, m.osImages, osImage)
	if err != nil {
		return "", fmt.Errorf("failed to create OS image: %w", err)
	}
	if created {
		log.Info("Created OS image", "deleted", deleted, "populated", populated)
	} else {
		log.V(1).Info("OS image already exists, skipping creation")
	}

	if !populated {
		// If the legacy snapshot was not populated, the v2 OS image controller creates the base image,
		// populates it and creates the snapshot.
		return osImageID, nil
	}

	// Create the base image and snapshot for the OS image.
	baseImageMetadata := convertedMetadata(snap.Metadata, deleted, map[string]string{
		apiv2.OSImageAnnotation: osImageID,
	}, imageFinalizer)
	baseImageMetadata.ID = osImageID
	baseImage := &apiv2.Image{
		Metadata: baseImageMetadata,
		Spec: apiv2.ImageSpec{
			RBDName: legacySnapshotRBDIDPrefix + snap.ID,
			Size:    size,
		},
		Status: apiv2.ImageStatus{
			State: apiv2.ImageStateAvailable,
			Size:  size,
		},
	}
	created, err = createIfMissing(ctx, m.images, baseImage)
	if err != nil {
		return "", fmt.Errorf("failed to create base image: %w", err)
	}
	if created {
		log.Info("Created base image", "imageId", baseImage.ID, "rbdName", baseImage.Spec.RBDName)
	} else {
		log.V(1).Info("Base image already exists, skipping", "imageId", baseImage.ID)
	}

	snapshotMetadata := convertedMetadata(snap.Metadata, deleted, map[string]string{
		apiv2.OSImageAnnotation: osImageID,
	}, snapshotFinalizer)
	snapshotMetadata.ID = osImageID
	snapshot := &apiv2.Snapshot{
		Metadata: snapshotMetadata,
		Spec: apiv2.SnapshotSpec{
			RBDName:    legacyImageSnapshotName,
			ImageRef:   baseImage.ID,
			Protection: apiv2.SnapshotProtectionProtected,
		},
		Status: apiv2.SnapshotStatus{
			State: convertedSnapshotState(snap.Status.State),
			Size:  size,
		},
	}
	created, err = createIfMissing(ctx, m.snapshots, snapshot)
	if err != nil {
		return "", fmt.Errorf("failed to create snapshot: %w", err)
	}
	if created {
		log.Info("Created snapshot", "snapshotId", snapshot.ID, "rbdName", snapshot.Spec.RBDName)
	} else {
		log.V(1).Info("Snapshot already exists, skipping", "snapshotId", snapshot.ID)
	}

	// Ensure the base image has a finalizer referencing the snapshot.
	if found, err := ensureFinalizer(ctx, m.images, baseImage.ID, snapshotParentImageFinalizer(snapshot.ID)); err != nil {
		return "", fmt.Errorf("failed to add finalizer to base image: %w", err)
	} else if !found {
		return "", fmt.Errorf("base image %s not found, cannot set snapshot finalizer", baseImage.ID)
	}

	// Ensure the OS image status references base image & snapshot. This also covers
	// re-runs where only the OS image object was created previously.
	osImage, err = m.osImages.Get(ctx, osImageID)
	if err != nil {
		return "", fmt.Errorf("failed to get OS image: %w", err)
	}
	if osImage.Status.BaseImageRef == nil || osImage.Status.SnapshotRef == nil {
		osImage.Status.BaseImageRef = &baseImage.ID
		osImage.Status.SnapshotRef = &snapshot.ID
		osImage.Status.Size = size
		if _, err := m.osImages.Update(ctx, osImage); err != nil {
			return "", fmt.Errorf("failed to set OS image refs: %w", err)
		}
	}

	return osImageID, nil
}

// migrateVolumeSnapshot migrates a legacy snapshot of a volume image to a v2
// snapshot. The snapshot keeps the legacy id (which is also its RBD snapshot
// name) and references the migrated volume image. It returns whether the
// snapshot now exists in the v2 store.
func (m *Migrator) migrateVolumeSnapshot(ctx context.Context, snap *legacy.Snapshot) (bool, error) {
	log := m.log.WithValues("snapshotId", snap.ID, "imageId", snap.Source.VolumeImageID)

	deleted, done := deletionState(snap.Metadata, legacySnapshotFinalizer)
	if done {
		log.V(1).Info("Legacy snapshot fully deleted, skipping")
		return false, nil
	}

	size, err := snapshotSize(snap)
	if err != nil {
		return false, err
	}

	snapshot := &apiv2.Snapshot{
		// The legacy volume image ID is the ID of the migrated volume.
		Metadata: convertedMetadata(snap.Metadata, deleted, map[string]string{
			apiv2.SourceVolumeIDAnnotation: snap.Source.VolumeImageID,
		}, snapshotFinalizer),
		Spec: apiv2.SnapshotSpec{
			RBDName:    snap.ID,
			ImageRef:   snap.Source.VolumeImageID,
			Protection: apiv2.SnapshotProtectionProtected,
		},
		Status: apiv2.SnapshotStatus{
			State: convertedSnapshotState(snap.Status.State),
			Size:  size,
		},
	}

	created, err := createIfMissing(ctx, m.snapshots, snapshot)
	if err != nil {
		return false, fmt.Errorf("failed to create snapshot: %w", err)
	}
	if created {
		log.Info("Created volume snapshot", "deleted", deleted)
	} else {
		log.V(1).Info("Volume snapshot already exists, skipping")
	}
	return true, nil
}

// migrateVolume migrates a legacy image to a v2 volume and, where applicable,
// the v2 image holding the RBD settings of the volume.
func (m *Migrator) migrateVolume(ctx context.Context, img *legacy.Image, snapshotsByID map[string]*legacy.Snapshot, snapMigration *snapshotMigration) error {
	log := m.log.WithValues("imageId", img.ID)

	deleted, done := deletionState(img.Metadata, legacyImageFinalizer)
	if done {
		log.V(1).Info("Legacy image fully deleted, skipping")
		return nil
	}

	var (
		source         apiv2.VolumeSource
		snapshotSource *string
	)

	switch {
	case img.Spec.Image == "" && img.Spec.SnapshotRef == nil:
		// Data volume: no source.
	case img.Spec.Image == "" && img.Spec.SnapshotRef != nil:
		// Restored volume.
		snapshotID := *img.Spec.SnapshotRef
		switch {
		case snapMigration.failed[snapshotID]:
			return fmt.Errorf("source snapshot %s migration failed", snapshotID)
		case snapMigration.volumeSnapshots[snapshotID]:
			source.Snapshot = &snapshotID
			snapshotSource = &snapshotID
		default:
			if snap, ok := snapshotsByID[snapshotID]; ok {
				if _, done := deletionState(snap.Metadata, legacySnapshotFinalizer); !done {
					return fmt.Errorf("source snapshot %s was not migrated", snapshotID)
				}
			}
			// The source snapshot was already fully deleted by the legacy
			// provider. Migrate the volume as standalone.
			log.V(1).Info("Source snapshot fully deleted, migrating volume as standalone", "snapshotId", snapshotID)
		}
	case img.Spec.Image != "":
		// OS volume.
		osImageID, snapshotID, err := m.migrateOSVolumeSource(ctx, log, img, snapshotsByID, snapMigration)
		if err != nil {
			return err
		}
		source.OSImage = &osImageID
		if snapshotID != "" {
			snapshotSource = &snapshotID
		}
	default:
		return fmt.Errorf("image has no image reference and no snapshot reference")
	}

	// Only pre-create the image object if the RBD image already exists, i.e.
	// the volume was available, or for data volumes (which are created empty
	// on demand). Otherwise the v2 volume controller creates the image once
	// the source of the volume is ready.
	available := img.Status.State == legacy.ImageStateAvailable
	skipImage := !available && (source.OSImage != nil || source.Snapshot != nil)
	if skipImage && deleted {
		// The legacy controller may already have created the RBD clone before
		// the volume became available. Keep a deletion-marked image record so
		// the v2 image controller removes it (a missing RBD image is
		// accepted). Don't set a snapshot source, so nothing is cloned and no
		// finalizer is held on the source snapshot.
		skipImage = false
		snapshotSource = nil
	}

	volume := &apiv2.Volume{
		Metadata: convertedMetadata(img.Metadata, deleted, nil, volumeFinalizer),
		Spec: apiv2.VolumeSpec{
			Size:             img.Spec.Size,
			Limits:           convertedLimits(img.Spec.Limits),
			VolumeEncryption: convertedEncryptionSpec(img.Spec.Encryption),
			Source:           source,
		},
		Status: convertedVolumeStatus(img, available),
	}
	volume.Status.ImageRef = img.ID

	created, err := createIfMissing(ctx, m.volumes, volume)
	if err != nil {
		return fmt.Errorf("failed to create volume: %w", err)
	}
	if created {
		log.Info("Created volume", "deleted", deleted, "available", available)
	} else {
		log.V(1).Info("Volume already exists, skipping creation")
	}

	if skipImage {
		log.V(1).Info("Skipping image creation, waiting for volume source to become ready")
		return nil
	}

	image := &apiv2.Image{
		Metadata: convertedMetadata(img.Metadata, deleted, nil, imageFinalizer),
		Spec: apiv2.ImageSpec{
			RBDName:        legacyImageRBDIDPrefix + img.ID,
			Size:           img.Spec.Size,
			WWN:            img.Spec.WWN,
			Limits:         convertedLimits(img.Spec.Limits),
			Encryption:     convertedImageEncryptionSpec(img.Spec.Encryption),
			SnapshotSource: snapshotSource,
		},
		Status: convertedImageStatus(img, available),
	}

	created, err = createIfMissing(ctx, m.images, image)
	if err != nil {
		return fmt.Errorf("failed to create image: %w", err)
	}
	if created {
		log.Info("Created image", "deleted", deleted, "available", available, "rbdName", image.Spec.RBDName)
	} else {
		log.V(1).Info("Image already exists, skipping creation")
	}

	if snapshotSource != nil {
		if err := m.ensureImageFinalizerOnSnapshot(ctx, *snapshotSource, img.ID); err != nil {
			return err
		}
	}

	return nil
}

// migrateOSVolumeSource resolves the OS image for a legacy OS volume image. If
// the image references a migrated legacy snapshot, the OS image chain already
// exists and the id of the migrated OS image snapshot is returned for the
// per-volume image to reference. Otherwise only the OS image object is
// created; the v2 controllers create the remaining objects and RBD data on
// first reconcile. If the snapshot object vanished, the OS image is created
// from the digest recorded in the snapshot reference, i.e. the digest the
// volume was created from. If the snapshot reference was never resolved (e.g.
// the volume was created shortly before the migration), the digest is
// resolved from the image reference.
func (m *Migrator) migrateOSVolumeSource(
	ctx context.Context,
	log logr.Logger,
	img *legacy.Image,
	snapshotsByID map[string]*legacy.Snapshot,
	snapMigration *snapshotMigration,
) (osImageID string, snapshotID string, err error) {
	if img.Spec.SnapshotRef != nil {
		legacySnapshotID := *img.Spec.SnapshotRef
		switch {
		case snapMigration.failed[legacySnapshotID]:
			return "", "", fmt.Errorf("snapshot %s migration failed", legacySnapshotID)
		default:
			if osImageID, ok := snapMigration.osImages[legacySnapshotID]; ok {
				return osImageID, osImageID, nil
			}
			if snap, ok := snapshotsByID[legacySnapshotID]; ok {
				if _, done := deletionState(snap.Metadata, legacySnapshotFinalizer); !done {
					return "", "", fmt.Errorf("referenced snapshot %s was not migrated", legacySnapshotID)
				}
			}
			// The referenced snapshot object is gone or was already fully deleted by the legacy provider.
			log.V(1).Info("Referenced OS image snapshot not migrated, creating OS image from recorded digest", "snapshotId", legacySnapshotID)
		}
	}

	osImageID, reference, err := m.osVolumeImageReference(ctx, log, img)
	if err != nil {
		return "", "", err
	}

	osImage := &apiv2.OSImage{
		Metadata: apiutilsMetadata(osImageID, osImageFinalizer),
		Spec: apiv2.OSImageSpec{
			Source: apiv2.OSImageSource{Reference: reference},
		},
	}
	created, err := createIfMissing(ctx, m.osImages, osImage)
	if err != nil {
		return "", "", fmt.Errorf("failed to create OS image: %w", err)
	}
	if created {
		log.Info("Created OS image", "osImageId", osImageID)
	}

	// The remaining chain (base image, snapshot) is created by the v2 OS image
	// controller on first reconcile.
	return osImageID, "", nil
}

// osVolumeImageReference returns the OS image id and the digest locked
// reference (locator@digest) for a legacy OS volume image. The legacy
// controller records the resolved manifest digest in the snapshot reference,
// which is preferred over resolving the image reference again: the image
// reference may carry a tag that has moved since the volume was created. The
// image reference is only resolved if no valid digest was recorded.
func (m *Migrator) osVolumeImageReference(ctx context.Context, log logr.Logger, img *legacy.Image) (osImageID string, reference string, err error) {
	if img.Spec.SnapshotRef != nil {
		d, err := digest.Parse(*img.Spec.SnapshotRef)
		if err == nil {
			ref, err := registry.ParseReference(img.Spec.Image)
			if err != nil {
				return "", "", fmt.Errorf("failed to parse image reference %q: %w", img.Spec.Image, err)
			}
			ref.Reference = d.String()
			log.Info("Using recorded digest of legacy image reference", "image", img.Spec.Image, "reference", ref.String())
			return d.Encoded(), ref.String(), nil
		}
		log.Info("Snapshot reference is not a valid digest, resolving digest from image reference", "snapshotRef", *img.Spec.SnapshotRef, "error", err.Error())
	}

	// Log the resolution result so digest skew to sibling volumes is visible.
	osImageID, reference, err = m.osImageResolver(ctx, img.Spec.Image, img.Spec.ImageArchitecture)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve image reference %q: %w", img.Spec.Image, err)
	}
	log.Info("Resolved legacy image reference", "image", img.Spec.Image, "reference", reference)
	return osImageID, reference, nil
}

// ensureImageFinalizerOnSnapshot adds the finalizer that blocks snapshot
// deletion until the cloned image has been flattened or deleted, mirroring what the
// v2 image controller records when cloning from a snapshot.
func (m *Migrator) ensureImageFinalizerOnSnapshot(ctx context.Context, snapshotID, imageID string) error {
	found, err := ensureFinalizer(ctx, m.snapshots, snapshotID, fmt.Sprintf("%s/%s", imageFinalizer, imageID))
	if err != nil {
		return err
	}
	if !found {
		m.log.V(1).Info("Source snapshot not found, cannot set image finalizer", "snapshotId", snapshotID, "imageId", imageID)
	}
	return nil
}

// snapshotParentImageFinalizer returns the finalizer the v2 snapshot
// controller maintains on the parent image to block image deletion until the
// snapshot has been deleted.
func snapshotParentImageFinalizer(snapshotID string) string {
	return fmt.Sprintf("%s/%s", snapshotFinalizer, snapshotID)
}

// ensureFinalizer adds finalizer to the object in the store if it is not
// already present. It returns false without error if the object does not
// exist.
func ensureFinalizer[E apiutils.Object](ctx context.Context, s store.Store[E], id, finalizer string) (bool, error) {
	obj, err := s.Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}

	for _, f := range obj.GetFinalizers() {
		if f == finalizer {
			return true, nil
		}
	}
	obj.SetFinalizers(append(obj.GetFinalizers(), finalizer))
	if _, err := s.Update(ctx, obj); err != nil {
		return false, fmt.Errorf("failed to add finalizer %q to %s: %w", finalizer, id, err)
	}
	return true, nil
}

// createIfMissing creates the object in the store. If the object already
// exists (idempotent re-run), it is not overwritten and false is returned.
func createIfMissing[E apiutils.Object](ctx context.Context, s store.Store[E], obj E) (bool, error) {
	if _, err := s.Create(ctx, obj); err != nil {
		if errors.Is(err, store.ErrAlreadyExists) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
