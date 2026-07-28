// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/testutils"
	"github.com/ironcore-dev/ceph-provider/internal/utils"
	irimeta "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iri "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	"github.com/ironcore-dev/ironcore/iri/common/idgen"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/storeutils/host"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	testVolumeClass = "fast"
	gib             = uint64(1024 * 1024 * 1024)
)

var _ = Describe("createVolumeFromIRI", func() {
	var (
		ctx           context.Context
		s             *Server
		volumeStore   *host.Store[*api.Volume]
		osImageStore  *host.Store[*api.OSImage]
		snapshotStore *host.Store[*api.Snapshot]
	)

	BeforeEach(func() {
		ctx = context.Background()
		volumeStore = testutils.NewStore[*api.Volume]()
		osImageStore = testutils.NewStore[*api.OSImage]()
		snapshotStore = testutils.NewStore[*api.Snapshot]()
		s = &Server{
			idGen:         idgen.Default,
			volumeStore:   volumeStore,
			osImageStore:  osImageStore,
			snapshotStore: snapshotStore,
			volumeClasses: fakeVolumeClassRegistry{
				testVolumeClass: {
					Name:         testVolumeClass,
					Capabilities: &iri.VolumeClassCapabilities{Tps: 100, Iops: 100},
				},
			},
			burstFactor:            10,
			burstDurationInSeconds: 15,
		}
	})

	newIRIVolume := func(size uint64, dataSource *iri.VolumeDataSource) *iri.Volume {
		volume := &iri.Volume{
			Metadata: &irimeta.ObjectMetadata{},
			Spec: &iri.VolumeSpec{
				Class:            testVolumeClass,
				VolumeDataSource: dataSource,
			},
		}
		if size > 0 {
			volume.Spec.Resources = &iri.VolumeResources{StorageBytes: int64(size)}
		}
		return volume
	}

	Context("with a snapshot data source", func() {
		createSnapshot := func(id, manager string, state api.SnapshotState, size uint64, deleting bool) {
			snapshot := &api.Snapshot{
				Metadata: apiutils.Metadata{ID: id},
				Status:   api.SnapshotStatus{State: state, Size: size},
			}
			if manager != "" {
				api.SetManagerLabel(snapshot, manager)
			}
			if deleting {
				now := time.Now()
				snapshot.DeletedAt = &now
			}
			_, err := snapshotStore.Create(ctx, snapshot)
			Expect(err).NotTo(HaveOccurred())
		}

		snapshotSource := func(id string) *iri.VolumeDataSource {
			return &iri.VolumeDataSource{SnapshotDataSource: &iri.SnapshotDataSource{SnapshotId: id}}
		}

		It("should fail for an unknown snapshot ID", func() {
			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, snapshotSource("unknown")))
			Expect(err).To(MatchError(store.ErrNotFound))
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})

		It("should use the snapshot size if no size is given", func() {
			createSnapshot("snap-1", api.VolumeManager, api.SnapshotStateReady, 5*gib, false)

			volume, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, snapshotSource("snap-1")))
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Size).To(Equal(5 * gib))
			Expect(volume.Spec.Source.Snapshot).To(HaveValue(Equal("snap-1")))
		})

		It("should keep a requested size larger than the snapshot size", func() {
			createSnapshot("snap-1", api.VolumeManager, api.SnapshotStateReady, 5*gib, false)

			volume, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(10*gib, snapshotSource("snap-1")))
			Expect(err).NotTo(HaveOccurred())
			Expect(volume.Spec.Size).To(Equal(10 * gib))
		})

		It("should fail if the requested size is smaller than the snapshot size", func() {
			createSnapshot("snap-1", api.VolumeManager, api.SnapshotStateReady, 5*gib, false)

			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(1*gib, snapshotSource("snap-1")))
			Expect(err).To(MatchError(ContainSubstring("must not be smaller than snapshot restore size")))
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})

		It("should fail if the snapshot is not managed by the volume manager", func() {
			createSnapshot("snap-1", "", api.SnapshotStateReady, 5*gib, false)

			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, snapshotSource("snap-1")))
			Expect(err).To(MatchError(utils.ErrSnapshotIsntManaged))
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})

		It("should fail if the snapshot is being deleted", func() {
			createSnapshot("snap-1", api.VolumeManager, api.SnapshotStateReady, 5*gib, true)

			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, snapshotSource("snap-1")))
			Expect(err).To(MatchError(ContainSubstring("is being deleted")))
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})

		It("should fail if the snapshot is not ready", func() {
			createSnapshot("snap-1", api.VolumeManager, api.SnapshotStatePending, 0, false)

			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, snapshotSource("snap-1")))
			Expect(err).To(MatchError(ContainSubstring("is not ready")))
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})
	})

	Context("with an image data source", func() {
		It("should fail without a size and not create an OS image", func() {
			dataSource := &iri.VolumeDataSource{
				ImageDataSource: &iri.ImageDataSource{Image: "example.org/os-image:latest"},
			}

			_, err := s.createVolumeFromIRI(ctx, logr.Discard(), newIRIVolume(0, dataSource))
			Expect(err).To(MatchError(ContainSubstring("must specify size when creating volume from image data source")))
			Expect(testutils.Len(osImageStore)).To(BeZero())
			Expect(testutils.Len(volumeStore)).To(BeZero())
		})
	})
})
