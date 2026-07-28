// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"

	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/omap"
	metav1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iriv1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("List VolumeSnapshot", func() {
	It("should list volume snapshots", func(ctx SpecContext) {
		By("creating a volume")
		createVolumeResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id:     "foo",
					Labels: map[string]string{"foo": "bar"},
				},
				Spec: &iriv1alpha1.VolumeSpec{
					Class: "foo",
					Resources: &iriv1alpha1.VolumeResources{
						StorageBytes: 1024 * 1024 * 1024,
					},
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		volumeId := createVolumeResp.Volume.Metadata.Id
		By("ensuring the volume has been created in volumes store")
		volume := &api.Volume{}
		Eventually(func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volumeId, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volumeId))
			Expect(json.Unmarshal(oMap[volumeId], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(volumeId)),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
		))

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: volumeId,
		})

		By("creating a volume snapshot for volume")
		createVolumeSnapshotResp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id:     "foo",
					Labels: map[string]string{"foo": "bar"},
				},
				Spec: &iriv1alpha1.VolumeSnapshotSpec{
					VolumeId: createVolumeResp.Volume.Metadata.Id,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		snapshotID := createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id
		By("ensuring snapshot has been created in snapshot store")
		snapshot := &api.Snapshot{}
		Eventually(ctx, func() *api.Snapshot {
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(snapshotID))
			Expect(json.Unmarshal(oMap[snapshotID], snapshot)).NotTo(HaveOccurred())
			return snapshot
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(snapshotID)),
			HaveField("Status.State", Equal(api.SnapshotStateReady)),
		))

		By("listing volume snapshots with volume snapshot id")
		Eventually(func() *iriv1alpha1.VolumeSnapshotStatus {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					Id: createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.VolumeSnapshots).NotTo(BeEmpty())
			Expect(resp.VolumeSnapshots).To(HaveLen(1))
			return resp.VolumeSnapshots[0].Status
		}).Should(SatisfyAll(
			HaveField("State", Equal(iriv1alpha1.VolumeSnapshotState_VOLUME_SNAPSHOT_READY)),
			HaveField("Size", Equal(int64(1024*1024*1024))),
		))

		DeferCleanup(volumeClient.DeleteVolumeSnapshot, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id,
		})

		By("creating another volume snapshot for volume")
		createVolumeSnapshotResp, err = volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id:     "foo1",
					Labels: map[string]string{"foo": "bar"},
				},
				Spec: &iriv1alpha1.VolumeSnapshotSpec{
					VolumeId: createVolumeResp.Volume.Metadata.Id,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		snapshotID = createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id
		By("ensuring snapshot has been created in snapshot store")
		snapshot1 := &api.Snapshot{}
		Eventually(ctx, func() *api.Snapshot {
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(snapshotID))
			Expect(json.Unmarshal(oMap[snapshotID], snapshot1)).NotTo(HaveOccurred())
			return snapshot1
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(snapshotID)),
			HaveField("Status.State", Equal(api.SnapshotStateReady)),
		))

		DeferCleanup(volumeClient.DeleteVolumeSnapshot, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id,
		})

		By("listing volume snapshots with label selector")
		Eventually(func() {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					LabelSelector: map[string]string{"foo": "bar"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.VolumeSnapshots).NotTo(BeEmpty())
			Expect(resp.VolumeSnapshots).To(HaveLen(2))
		})

		By("listing volume snapshots with wrong label selector")
		Eventually(func() {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					LabelSelector: map[string]string{"foo": "foo"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.VolumeSnapshots).To(BeEmpty())
			Expect(resp.VolumeSnapshots).To(HaveLen(0))
		})
	})

	It("should list a volume snapshot whose volume has been deleted", func(ctx SpecContext) {
		By("creating a volume")
		createVolumeResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec: &iriv1alpha1.VolumeSpec{
					Class: "foo",
					Resources: &iriv1alpha1.VolumeResources{
						StorageBytes: 1024 * 1024 * 1024,
					},
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		volumeID := createVolumeResp.Volume.Metadata.Id

		Eventually(ctx, func() *api.Volume {
			volume := &api.Volume{}
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volumeID))
			Expect(json.Unmarshal(oMap[volumeID], volume)).To(Succeed())
			return volume
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("creating a volume snapshot")
		createVolumeSnapshotResp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec: &iriv1alpha1.VolumeSnapshotSpec{
					VolumeId: volumeID,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		snapshotID := createVolumeSnapshotResp.VolumeSnapshot.Metadata.Id
		DeferCleanup(volumeClient.DeleteVolumeSnapshot, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: snapshotID,
		})

		Eventually(ctx, func() *api.Snapshot {
			snapshot := &api.Snapshot{}
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(snapshotID))
			Expect(json.Unmarshal(oMap[snapshotID], snapshot)).To(Succeed())
			return snapshot
		}).Should(HaveField("Status.State", Equal(api.SnapshotStateReady)))

		By("deleting the volume")
		_, err = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: volumeID,
		})
		Expect(err).NotTo(HaveOccurred())
		Eventually(ctx, func() map[string][]byte {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			return oMap
		}).ShouldNot(HaveKey(volumeID))

		By("listing all volume snapshots")
		resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.VolumeSnapshots).To(ContainElement(SatisfyAll(
			HaveField("Metadata.Id", Equal(snapshotID)),
			HaveField("Spec.VolumeId", Equal(volumeID)),
		)))

		By("listing the volume snapshot by ID")
		resp, err = volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
			Filter: &iriv1alpha1.VolumeSnapshotFilter{
				Id: snapshotID,
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.VolumeSnapshots).To(ConsistOf(HaveField("Spec.VolumeId", Equal(volumeID))))
	})
})
