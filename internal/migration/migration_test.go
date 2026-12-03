// SPDX-FileCopyrightText: SAP SE or an SAP affiliate company and IronCore contributors
// SPDX-License-Identifier: Apache-2.0

package migration

import (
	"context"
	"strings"
	"time"

	"github.com/go-logr/logr"
	apiv2 "github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/migration/legacy"
	"github.com/ironcore-dev/ceph-provider/internal/testutils"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/storeutils/host"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var testCtx = context.Background()

func ptrTo[T any](v T) *T {
	return &v
}

var (
	testDigestHex       = strings.Repeat("a", 64)
	testDigest          = "sha256:" + testDigestHex
	testLockedReference = "registry.example.com/os-images/gardenlinux@" + testDigest
)

// stubResolver resolves every reference to the test digest without contacting
// a registry.
func stubResolver(_ context.Context, _ string, _ *string) (string, string, error) {
	return testDigestHex, testLockedReference, nil
}

func newMigrator(
	legacyImages store.Store[*legacy.Image],
	legacySnapshots store.Store[*legacy.Snapshot],
	volumes store.Store[*apiv2.Volume],
	images store.Store[*apiv2.Image],
	snapshots store.Store[*apiv2.Snapshot],
	osImages store.Store[*apiv2.OSImage],
) *Migrator {
	m, err := NewMigrator(logr.Discard(), legacyImages, legacySnapshots, volumes, images, snapshots, osImages)
	Expect(err).NotTo(HaveOccurred())
	return m
}

var _ = Describe("Migrator", func() {
	var (
		legacyImages    *host.Store[*legacy.Image]
		legacySnapshots *host.Store[*legacy.Snapshot]
		volumes         *host.Store[*apiv2.Volume]
		images          *host.Store[*apiv2.Image]
		snapshots       *host.Store[*apiv2.Snapshot]
		osImages        *host.Store[*apiv2.OSImage]
		migrator        *Migrator
	)

	BeforeEach(func() {
		legacyImages = testutils.NewStore[*legacy.Image]()
		legacySnapshots = testutils.NewStore[*legacy.Snapshot]()
		volumes = testutils.NewStore[*apiv2.Volume]()
		images = testutils.NewStore[*apiv2.Image]()
		snapshots = testutils.NewStore[*apiv2.Snapshot]()
		osImages = testutils.NewStore[*apiv2.OSImage]()
		migrator = newMigrator(legacyImages, legacySnapshots, volumes, images, snapshots, osImages)
		migrator.osImageResolver = stubResolver
	})

	Describe("OS images", func() {
		It("migrates a ready OS image snapshot with the full object chain", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			osImage, err := osImages.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.Spec.Source.Reference).To(Equal(testLockedReference))
			Expect(osImage.Status.State).To(Equal(apiv2.OSImageStateAvailable))
			Expect(osImage.Status.Size).To(Equal(uint64(1024)))
			Expect(osImage.Finalizers).To(ConsistOf("os-image"))

			baseImage, err := images.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(baseImage.Spec.RBDName).To(Equal("snap_" + testDigest))
			Expect(baseImage.Spec.Size).To(Equal(uint64(1024)))
			Expect(baseImage.Annotations).To(HaveKeyWithValue("os-image-id", testDigestHex))
			Expect(baseImage.Finalizers).To(ConsistOf("image", "snapshot/"+testDigestHex))
			Expect(baseImage.Status.State).To(Equal(apiv2.ImageStateAvailable))

			snapshot, err := snapshots.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Spec.RBDName).To(Equal("v1"))
			Expect(snapshot.Spec.ImageRef).To(Equal(testDigestHex))
			Expect(snapshot.Spec.Protection).To(Equal(apiv2.SnapshotProtectionProtected))
			Expect(snapshot.Annotations).To(HaveKeyWithValue("os-image-id", testDigestHex))
			Expect(snapshot.Finalizers).To(ConsistOf("snapshot"))
			Expect(snapshot.Status.State).To(Equal(apiv2.SnapshotStateReady))
			Expect(snapshot.Status.Size).To(Equal(uint64(1024)))

			Expect(*osImage.Status.BaseImageRef).To(Equal(baseImage.ID))
			Expect(*osImage.Status.SnapshotRef).To(Equal(snapshot.ID))
		})

		It("migrates a populated OS image snapshot with the full chain but a pending snapshot", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStatePopulated, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			osImage, err := osImages.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.Status.State).To(Equal(apiv2.OSImageStateAvailable))
			Expect(osImage.Status.BaseImageRef).NotTo(BeNil())

			snapshot, err := snapshots.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Status.State).To(Equal(apiv2.SnapshotStatePending))
		})

		It("only creates a skeleton OS image for a pending legacy snapshot", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			osImage, err := osImages.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.Spec.Source.Reference).To(Equal(testLockedReference))
			Expect(osImage.Finalizers).To(ConsistOf("os-image"))

			_, err = images.Get(testCtx, testDigestHex)
			Expect(err).To(MatchError(store.ErrNotFound))
			_, err = snapshots.Get(testCtx, testDigestHex)
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("migrates a deleted OS image snapshot keeping the deletion state", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, DeletedAt: ptrTo(time.Now()), Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			osImage, err := osImages.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.DeletedAt).NotTo(BeNil())
			Expect(osImage.Finalizers).To(ConsistOf("os-image"))

			snapshot, err := snapshots.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.DeletedAt).NotTo(BeNil())
			Expect(snapshot.Finalizers).To(ConsistOf("snapshot"))
		})

		It("skips an OS image snapshot whose deletion already completed", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, DeletedAt: ptrTo(time.Now())},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			_, err = osImages.Get(testCtx, testDigestHex)
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("reports an error for an OS image snapshot with a non-digest id", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "not-a-digest", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			err = migrator.Run(testCtx)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to migrate OS image from snapshot not-a-digest"))

			osImageList, err := osImages.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImageList).To(BeEmpty())
		})
	})

	Describe("volume snapshots", func() {
		It("migrates a ready volume snapshot", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "vol-1"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 2048},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			snapshot, err := snapshots.Get(testCtx, "snap-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Spec.RBDName).To(Equal("snap-1"))
			Expect(snapshot.Spec.ImageRef).To(Equal("vol-1"))
			Expect(snapshot.Spec.Protection).To(Equal(apiv2.SnapshotProtectionProtected))
			Expect(snapshot.Finalizers).To(ConsistOf("snapshot"))
			Expect(snapshot.Status.State).To(Equal(apiv2.SnapshotStateReady))
			Expect(snapshot.Status.Size).To(Equal(uint64(2048)))
			Expect(snapshot.Annotations).To(HaveKeyWithValue(apiv2.SourceVolumeIDAnnotation, "vol-1"))

			// The parent volume does not exist, no finalizer is added. The v2
			// snapshot controller adds it once the parent image exists.
			_, err = images.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("blocks deletion of the snapshot parent image", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-vol-1"},
				Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			_, err = legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "vol-1"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 2048},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Finalizers).To(ContainElement("snapshot/snap-1"))
		})

		It("migrates a deleted volume snapshot keeping the deletion state", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "vol-1"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 2048},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			snapshot, err := snapshots.Get(testCtx, "snap-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.DeletedAt).NotTo(BeNil())
			Expect(snapshot.Finalizers).To(ConsistOf("snapshot"))
		})

		It("skips a volume snapshot whose deletion already completed", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", DeletedAt: ptrTo(time.Now())},
				Source:   legacy.SnapshotSource{VolumeImageID: "vol-1"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 2048},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			_, err = snapshots.Get(testCtx, "snap-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		Describe("parent image finalizer of an already migrated snapshot", func() {
			BeforeEach(func() {
				_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
					Metadata: apiutils.Metadata{
						ID:          "snap-1",
						Annotations: map[string]string{migratedAnnotation: "true"},
						Finalizers:  []string{"snapshot"},
					},
					Source: legacy.SnapshotSource{VolumeImageID: "vol-1"},
					Status: legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 2048},
				})
				Expect(err).NotTo(HaveOccurred())

				_, err = images.Create(testCtx, &apiv2.Image{
					Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
					Spec:     apiv2.ImageSpec{RBDName: "img_vol-1", Size: 4096},
				})
				Expect(err).NotTo(HaveOccurred())
			})

			It("does not add the finalizer if the v2 snapshot no longer exists", func() {
				Expect(migrator.Run(testCtx)).To(Succeed())

				image, err := images.Get(testCtx, "vol-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(image.Finalizers).To(ConsistOf("image"))
			})

			It("does not add the finalizer if the v2 snapshot is being deleted", func() {
				_, err := snapshots.Create(testCtx, &apiv2.Snapshot{
					Metadata: apiutils.Metadata{ID: "snap-1", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"snapshot"}},
					Spec:     apiv2.SnapshotSpec{RBDName: "snap-1", ImageRef: "vol-1"},
				})
				Expect(err).NotTo(HaveOccurred())

				Expect(migrator.Run(testCtx)).To(Succeed())

				image, err := images.Get(testCtx, "vol-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(image.Finalizers).To(ConsistOf("image"))
			})

			It("repairs the missing finalizer if the v2 snapshot is live", func() {
				_, err := snapshots.Create(testCtx, &apiv2.Snapshot{
					Metadata: apiutils.Metadata{ID: "snap-1", Finalizers: []string{"snapshot"}},
					Spec:     apiv2.SnapshotSpec{RBDName: "snap-1", ImageRef: "vol-1"},
				})
				Expect(err).NotTo(HaveOccurred())

				Expect(migrator.Run(testCtx)).To(Succeed())

				image, err := images.Get(testCtx, "vol-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(image.Finalizers).To(ConsistOf("image", "snapshot/snap-1"))
			})
		})
	})

	Describe("data volumes", func() {
		It("migrates an available encrypted volume with limits and access", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size: 4096,
					WWN:  "wwn-vol-1",
					Limits: legacy.Limits{
						legacy.IOPSLimit: 1000,
					},
					Encryption: &legacy.EncryptionSpec{
						Type:                legacy.EncryptionTypeEncrypted,
						EncryptedPassphrase: []byte("passphrase"),
					},
				},
				Status: legacy.ImageStatus{
					State:      legacy.ImageStateAvailable,
					Encryption: legacy.EncryptionStateHeaderSet,
					Access: &legacy.ImageAccess{
						Monitors: "mon-1",
						Handle:   "img_vol-1",
						User:     "user",
						UserKey:  "key",
					},
					Size: 4096,
				},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Size).To(Equal(uint64(4096)))
			Expect(volume.Spec.Limits).To(Equal(apiv2.Limits{apiv2.LimitType(legacy.IOPSLimit): 1000}))
			Expect(volume.Spec.VolumeEncryption.Type).To(Equal(apiv2.VolumeEncryptionTypeEncrypted))
			Expect(volume.Spec.VolumeEncryption.EncryptedPassphrase).To(Equal([]byte("passphrase")))
			Expect(volume.Spec.Source.OSImage).To(BeNil())
			Expect(volume.Spec.Source.Snapshot).To(BeNil())
			Expect(volume.Finalizers).To(ConsistOf("volume"))
			Expect(volume.Status.State).To(Equal(apiv2.VolumeStateAvailable))
			Expect(volume.Status.VolumeEncryption).To(Equal(apiv2.VolumeEncryptionStateHeaderSet))
			Expect(volume.Status.ImageRef).To(Equal("vol-1"))
			Expect(volume.Status.Access).To(Equal(&apiv2.VolumeAccess{
				Monitors: "mon-1",
				Handle:   "img_vol-1",
				WWN:      "wwn-vol-1",
				User:     "user",
				UserKey:  "key",
			}))

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Spec.RBDName).To(Equal("img_vol-1"))
			Expect(image.Spec.WWN).To(Equal("wwn-vol-1"))
			Expect(image.Spec.Size).To(Equal(uint64(4096)))
			Expect(image.Spec.Limits).To(Equal(apiv2.Limits{apiv2.LimitType(legacy.IOPSLimit): 1000}))
			Expect(image.Spec.Encryption.Type).To(Equal(apiv2.EncryptionTypeEncrypted))
			Expect(image.Spec.Encryption.EncryptedPassphrase).To(Equal([]byte("passphrase")))
			Expect(image.Spec.SnapshotSource).To(BeNil())
			Expect(image.Finalizers).To(ConsistOf("image"))
			Expect(image.Status.State).To(Equal(apiv2.ImageStateAvailable))
			Expect(image.Status.Encryption).To(Equal(apiv2.EncryptionStateHeaderSet))
			Expect(image.Status.Access).To(Equal(&apiv2.ImageAccess{
				Monitors: "mon-1",
				Handle:   "img_vol-1",
				User:     "user",
				UserKey:  "key",
			}))
		})

		It("migrates a pending volume without status data", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size: 4096,
					WWN:  "wwn-vol-1",
				},
				Status: legacy.ImageStatus{State: legacy.ImageStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.VolumeEncryption.Type).To(Equal(apiv2.VolumeEncryptionTypeUnencrypted))
			Expect(volume.Status.State).To(Equal(apiv2.VolumeStatePending))
			Expect(volume.Status.VolumeEncryption).To(BeEmpty())
			Expect(volume.Status.Access).To(BeNil())

			// Data volumes always get their image, so that the v2 image
			// controller creates the empty RBD image with the adopted name.
			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Spec.RBDName).To(Equal("img_vol-1"))
			Expect(image.Spec.WWN).To(Equal("wwn-vol-1"))
			Expect(image.Status.State).To(Equal(apiv2.ImageStatePending))
			Expect(image.Status.Access).To(BeNil())
		})

		It("keeps the encryption header state of a pending encrypted volume", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size: 4096,
					WWN:  "wwn-vol-1",
					Encryption: &legacy.EncryptionSpec{
						Type:                legacy.EncryptionTypeEncrypted,
						EncryptedPassphrase: []byte("passphrase"),
					},
				},
				Status: legacy.ImageStatus{
					State:      legacy.ImageStatePending,
					Encryption: legacy.EncryptionStateHeaderSet,
				},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			// The RBD image is already formatted: the image controller must
			// neither format it again nor flatten it without encryption.
			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Status.State).To(Equal(apiv2.ImageStatePending))
			Expect(image.Status.Encryption).To(Equal(apiv2.EncryptionStateHeaderSet))
		})

		It("migrates a deleted volume keeping the deletion state", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size: 4096,
					WWN:  "wwn-vol-1",
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.DeletedAt).NotTo(BeNil())
			Expect(volume.Finalizers).To(ConsistOf("volume"))

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.DeletedAt).NotTo(BeNil())
			Expect(image.Finalizers).To(ConsistOf("image"))
		})

		It("skips a volume whose deletion already completed", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", DeletedAt: ptrTo(time.Now())},
				Spec:     legacy.ImageSpec{Size: 4096},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			_, err = volumes.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
			_, err = images.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("does not overwrite an existing volume on a re-run", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-vol-1"},
				Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			existing, err := volumes.Create(testCtx, &apiv2.Volume{
				Metadata: apiutils.Metadata{ID: "vol-1"},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Size).To(Equal(existing.Spec.Size))
			Expect(volume.ResourceVersion).To(Equal(existing.ResourceVersion))

			// The image belonging to the volume is still created.
			_, err = images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("restored volumes", func() {
		BeforeEach(func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "parent-vol"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 4096},
			})
			Expect(err).NotTo(HaveOccurred())
		})

		It("migrates a volume restored from a snapshot and links it to the snapshot", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					WWN:         "wwn-vol-1",
					SnapshotRef: ptrTo("snap-1"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.Snapshot).To(Equal("snap-1"))
			Expect(volume.Spec.Source.OSImage).To(BeNil())

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*image.Spec.SnapshotSource).To(Equal("snap-1"))

			snapshot, err := snapshots.Get(testCtx, "snap-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Finalizers).To(ContainElement("image/vol-1"))
		})

		It("skips the image for a pending restored volume", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					SnapshotRef: ptrTo("snap-1"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.Snapshot).To(Equal("snap-1"))

			_, err = images.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("keeps a deletion-marked image for a deleted pending restored volume", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					SnapshotRef: ptrTo("snap-1"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.DeletedAt).NotTo(BeNil())
			Expect(volume.Status.ImageRef).To(Equal("vol-1"))

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.DeletedAt).NotTo(BeNil())
			Expect(image.Finalizers).To(ConsistOf("image"))
			Expect(image.Spec.RBDName).To(Equal(legacyImageRBDIDPrefix + "vol-1"))
			Expect(image.Spec.SnapshotSource).To(BeNil())
			Expect(image.Status.State).To(Equal(apiv2.ImageStatePending))

			snapshot, err := snapshots.Get(testCtx, "snap-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Finalizers).NotTo(ContainElement("image/vol-1"))
		})

		It("migrates a volume whose source snapshot was deleted", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-del", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "parent-vol"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 4096},
			})
			Expect(err).NotTo(HaveOccurred())

			_, err = legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					SnapshotRef: ptrTo("snap-del"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.Snapshot).To(Equal("snap-del"))

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*image.Spec.SnapshotSource).To(Equal("snap-del"))

			snapshot, err := snapshots.Get(testCtx, "snap-del")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.DeletedAt).NotTo(BeNil())
			Expect(snapshot.Finalizers).To(ContainElement("image/vol-1"))
		})

		It("migrates a volume with a vanished source snapshot as standalone", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					SnapshotRef: ptrTo("snap-gone"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Source.Snapshot).To(BeNil())

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Spec.SnapshotSource).To(BeNil())
		})
	})

	Describe("OS volumes", func() {
		BeforeEach(func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())
		})

		It("migrates an available volume using an OS image", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					WWN:         "wwn-vol-1",
					Image:       "registry.example.com/os-images/gardenlinux:v1",
					SnapshotRef: ptrTo(testDigest),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.OSImage).To(Equal(testDigestHex))
			Expect(volume.Spec.Source.Snapshot).To(BeNil())

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Spec.RBDName).To(Equal("img_vol-1"))
			Expect(*image.Spec.SnapshotSource).To(Equal(testDigestHex))
			Expect(image.Status.State).To(Equal(apiv2.ImageStateAvailable))

			snapshot, err := snapshots.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Finalizers).To(ContainElement("image/vol-1"))
		})

		It("keeps a deletion-marked image for a deleted pending OS volume", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					WWN:         "wwn-vol-1",
					Image:       "registry.example.com/os-images/gardenlinux:v1",
					SnapshotRef: ptrTo(testDigest),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.DeletedAt).NotTo(BeNil())
			Expect(*volume.Spec.Source.OSImage).To(Equal(testDigestHex))
			Expect(volume.Status.ImageRef).To(Equal("vol-1"))

			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.DeletedAt).NotTo(BeNil())
			Expect(image.Finalizers).To(ConsistOf("image"))
			Expect(image.Spec.RBDName).To(Equal(legacyImageRBDIDPrefix + "vol-1"))
			Expect(image.Spec.SnapshotSource).To(BeNil())
			Expect(image.Status.State).To(Equal(apiv2.ImageStatePending))

			snapshot, err := snapshots.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Finalizers).NotTo(ContainElement("image/vol-1"))
		})

		It("resolves the digest for a volume with an unresolved image reference", func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:              4096,
					Image:             "registry.example.com/os-images/gardenlinux:v1",
					ImageArchitecture: ptrTo("amd64"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStatePending},
			})
			Expect(err).NotTo(HaveOccurred())

			migrator.osImageResolver = func(_ context.Context, reference string, arch *string) (string, string, error) {
				Expect(arch).To(Equal(ptrTo("amd64")))
				return stubResolver(testCtx, reference, arch)
			}

			Expect(migrator.Run(testCtx)).To(Succeed())

			osImage, err := osImages.Get(testCtx, testDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.Spec.Source.Reference).To(Equal(testLockedReference))
			Expect(osImage.Finalizers).To(ConsistOf("os-image"))

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.OSImage).To(Equal(testDigestHex))

			// The v2 volume controller creates the image once the OS image is
			// available.
			_, err = images.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("uses the recorded digest for a volume whose referenced snapshot vanished", func() {
			vanishedDigestHex := strings.Repeat("b", 64)
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					WWN:         "wwn-vol-1",
					Image:       "registry.example.com/os-images/gardenlinux:v1",
					SnapshotRef: ptrTo("sha256:" + vanishedDigestHex),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			resolverCalled := false
			migrator.osImageResolver = func(ctx context.Context, reference string, arch *string) (string, string, error) {
				resolverCalled = true
				return stubResolver(ctx, reference, arch)
			}

			Expect(migrator.Run(testCtx)).To(Succeed())
			Expect(resolverCalled).To(BeFalse())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*volume.Spec.Source.OSImage).To(Equal(vanishedDigestHex))

			osImage, err := osImages.Get(testCtx, vanishedDigestHex)
			Expect(err).NotTo(HaveOccurred())
			Expect(osImage.Spec.Source.Reference).To(Equal("registry.example.com/os-images/gardenlinux@sha256:" + vanishedDigestHex))
			Expect(osImage.Finalizers).To(ConsistOf("os-image"))

			// The (presumably flattened) volume image is migrated without a
			// snapshot source.
			image, err := images.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Spec.SnapshotSource).To(BeNil())
		})

		It("skips volumes referencing a snapshot that failed to migrate", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "not-a-digest", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			_, err = legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec: legacy.ImageSpec{
					Size:        4096,
					Image:       "registry.example.com/os-images/gardenlinux:v1",
					SnapshotRef: ptrTo("not-a-digest"),
				},
				Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			// Unrelated volume still migrates.
			_, err = legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-2", Finalizers: []string{"image"}},
				Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-vol-2"},
				Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			err = migrator.Run(testCtx)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to migrate image vol-1"))

			_, err = volumes.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))

			_, err = volumes.Get(testCtx, "vol-2")
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("migration marker", func() {
		BeforeEach(func() {
			_, err := legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-1", Finalizers: []string{"image"}},
				Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-vol-1"},
				Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())
		})

		// removeMigratedVolume simulates a full deletion of the migrated volume
		// in v2: the finalizers are removed and the object leaves the store.
		removeMigratedVolume := func() {
			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volumes.Delete(testCtx, volume.ID)).To(Succeed())
			volume, err = volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			volume.Finalizers = nil
			_, err = volumes.Update(testCtx, volume)
			Expect(err).NotTo(HaveOccurred())
			_, err = volumes.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		}

		It("does not resurrect a volume deleted in v2 on re-run", func() {
			Expect(migrator.Run(testCtx)).To(Succeed())
			removeMigratedVolume()

			Expect(migrator.Run(testCtx)).To(Succeed())

			_, err := volumes.Get(testCtx, "vol-1")
			Expect(err).To(MatchError(store.ErrNotFound))
		})

		It("does not overwrite volumes changed in v2 on re-run", func() {
			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err := volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			volume.Spec.Size = 8192
			_, err = volumes.Update(testCtx, volume)
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			volume, err = volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Size).To(Equal(uint64(8192)))
		})

		It("marks migrated legacy objects but still handles unmarked legacy objects", func() {
			Expect(migrator.Run(testCtx)).To(Succeed())

			image, err := legacyImages.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Annotations).To(HaveKey(migratedAnnotation))

			// Legacy objects showing up later (without the marker) are still
			// migrated.
			_, err = legacyImages.Create(testCtx, &legacy.Image{
				Metadata: apiutils.Metadata{ID: "vol-late", Finalizers: []string{"image"}},
				Spec:     legacy.ImageSpec{Size: 4096},
				Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(Succeed())

			_, err = volumes.Get(testCtx, "vol-late")
			Expect(err).NotTo(HaveOccurred())
		})

		It("retries failed objects on the next run", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "not-a-digest", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(migrator.Run(testCtx)).To(MatchError(ContainSubstring("not-a-digest")))

			// Only successfully handled legacy objects are marked as migrated.
			image, err := legacyImages.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(image.Annotations).To(HaveKey(migratedAnnotation))
			snapshot, err := legacySnapshots.Get(testCtx, "not-a-digest")
			Expect(err).NotTo(HaveOccurred())
			Expect(snapshot.Annotations).NotTo(HaveKey(migratedAnnotation))

			// The failing legacy objects have been handled out of band (e.g. by
			// removing them from the legacy store after draining their
			// finalizers).
			Expect(legacySnapshots.Delete(testCtx, "not-a-digest")).To(Succeed())
			snapshot, err = legacySnapshots.Get(testCtx, "not-a-digest")
			Expect(err).NotTo(HaveOccurred())
			snapshot.Finalizers = nil
			_, err = legacySnapshots.Update(testCtx, snapshot)
			Expect(err).NotTo(HaveOccurred())
			_, err = legacySnapshots.Get(testCtx, "not-a-digest")
			Expect(err).To(MatchError(store.ErrNotFound))

			Expect(migrator.Run(testCtx)).To(Succeed())

			// The previously migrated volume is not touched by the second run.
			_, err = volumes.Get(testCtx, "vol-1")
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("idempotency", func() {
		It("produces the same objects when run twice", func() {
			_, err := legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: testDigest, Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{IronCoreImage: testLockedReference},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 1024},
			})
			Expect(err).NotTo(HaveOccurred())

			_, err = legacySnapshots.Create(testCtx, &legacy.Snapshot{
				Metadata: apiutils.Metadata{ID: "snap-1", Finalizers: []string{"snapshot"}},
				Source:   legacy.SnapshotSource{VolumeImageID: "parent-vol"},
				Status:   legacy.SnapshotStatus{State: legacy.SnapshotStateReady, Size: 4096},
			})
			Expect(err).NotTo(HaveOccurred())

			for _, img := range []*legacy.Image{
				{
					Metadata: apiutils.Metadata{ID: "vol-data", Finalizers: []string{"image"}},
					Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-data"},
					Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
				},
				{
					Metadata: apiutils.Metadata{ID: "vol-os", Finalizers: []string{"image"}},
					Spec: legacy.ImageSpec{
						Size:        4096,
						WWN:         "wwn-os",
						Image:       "registry.example.com/os-images/gardenlinux:v1",
						SnapshotRef: ptrTo(testDigest),
					},
					Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
				},
				{
					Metadata: apiutils.Metadata{ID: "vol-restored", Finalizers: []string{"image"}},
					Spec: legacy.ImageSpec{
						Size:        4096,
						WWN:         "wwn-restored",
						SnapshotRef: ptrTo("snap-1"),
					},
					Status: legacy.ImageStatus{State: legacy.ImageStateAvailable},
				},
				{
					Metadata: apiutils.Metadata{ID: "vol-pending", Finalizers: []string{"image"}},
					Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-pending"},
					Status:   legacy.ImageStatus{State: legacy.ImageStatePending},
				},
				{
					Metadata: apiutils.Metadata{ID: "vol-deleted", DeletedAt: ptrTo(time.Now()), Finalizers: []string{"image"}},
					Spec:     legacy.ImageSpec{Size: 4096, WWN: "wwn-deleted"},
					Status:   legacy.ImageStatus{State: legacy.ImageStateAvailable},
				},
			} {
				_, err := legacyImages.Create(testCtx, img)
				Expect(err).NotTo(HaveOccurred())
			}

			Expect(migrator.Run(testCtx)).To(Succeed())

			firstVolumes, err := volumes.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			firstImages, err := images.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			firstSnapshots, err := snapshots.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			firstOSImages, err := osImages.List(testCtx)
			Expect(err).NotTo(HaveOccurred())

			Expect(firstVolumes).To(HaveLen(5))
			Expect(firstImages).To(HaveLen(5 + 1)) // 4 volume images + 1 base image
			Expect(firstSnapshots).To(HaveLen(2))
			Expect(firstOSImages).To(HaveLen(1))

			Expect(migrator.Run(testCtx)).To(Succeed())

			secondVolumes, err := volumes.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			secondImages, err := images.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			secondSnapshots, err := snapshots.List(testCtx)
			Expect(err).NotTo(HaveOccurred())
			secondOSImages, err := osImages.List(testCtx)
			Expect(err).NotTo(HaveOccurred())

			Expect(secondVolumes).To(ConsistOf(firstVolumes))
			Expect(secondImages).To(ConsistOf(firstImages))
			Expect(secondSnapshots).To(ConsistOf(firstSnapshots))
			Expect(secondOSImages).To(ConsistOf(firstOSImages))
		})
	})
})
