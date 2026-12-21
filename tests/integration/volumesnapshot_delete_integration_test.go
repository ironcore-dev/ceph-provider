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

var _ = Describe("Delete VolumeSnapshot", func() {
	It("should delete a volume snapshot", func(ctx SpecContext) {
		By("creating a volume")
		createResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "foo",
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

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: createResp.Volume.Metadata.Id,
		})

		By("ensuring volume has been created in volumes store")
		volume := &api.Volume{}
		Eventually(ctx, func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", createResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(createResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[createResp.Volume.Metadata.Id], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(createResp.Volume.Metadata.Id)),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
		))

		By("ensuring volume is in available state")
		Eventually(func() *iriv1alpha1.VolumeStatus {
			resp, err := volumeClient.ListVolumes(ctx, &iriv1alpha1.ListVolumesRequest{
				Filter: &iriv1alpha1.VolumeFilter{
					Id: createResp.Volume.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Volumes).NotTo(BeEmpty())
			return resp.Volumes[0].Status
		}).Should(SatisfyAll(
			HaveField("State", Equal(iriv1alpha1.VolumeState_VOLUME_AVAILABLE)),
		))

		By("creating a volume snapshot")
		createSnapshotResp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "foo-snap",
				},
				Spec: &iriv1alpha1.VolumeSnapshotSpec{
					VolumeId: createResp.Volume.Metadata.Id,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		snapshotID := createSnapshotResp.VolumeSnapshot.Metadata.Id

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

		By("ensuring volume snapshot is in available state and restore size have been updated")
		Eventually(func() *iriv1alpha1.VolumeSnapshotStatus {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					Id: snapshotID,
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

		By("deleting volume snapshot with snapshot Id")
		Eventually(func() error {
			_, err = volumeClient.DeleteVolumeSnapshot(ctx, &iriv1alpha1.DeleteVolumeSnapshotRequest{
				VolumeSnapshotId: snapshotID,
			})
			return err
		}).ShouldNot(HaveOccurred())

		By("listing volume snapshot with snapshot ID to check snapshot is deleted")
		Eventually(func() {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					Id: snapshotID,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.VolumeSnapshots).To(BeEmpty())
		})

		By("ensuring the image has been deleted from snapshot store")
		Eventually(func() {
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).NotTo(HaveKey(snapshotID))
		})
	})

	It("should delete a volume snapshot whose parent image is already deleted", func(ctx SpecContext) {
		By("creating a volume")
		createResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "snap-parent-gone",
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
		volumeID := createResp.Volume.Metadata.Id

		By("ensuring volume is in available state")
		Eventually(ctx, func() *api.Volume {
			volume := &api.Volume{}
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volumeID))
			Expect(json.Unmarshal(oMap[volumeID], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("marking the parent image as pending in the omap")
		oMap, err := ioctx.GetOmapValues(omap.NameImages, "", volumeID, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(oMap).To(HaveKey(volumeID))
		image := &api.Image{}
		Expect(json.Unmarshal(oMap[volumeID], image)).To(Succeed())
		image.Status.State = api.ImageStatePending
		data, err := json.Marshal(image)
		Expect(err).NotTo(HaveOccurred())
		Expect(ioctx.SetOmap(omap.NameImages, map[string][]byte{volumeID: data})).To(Succeed())

		By("creating a volume snapshot")
		createSnapshotResp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec: &iriv1alpha1.VolumeSnapshotSpec{
					VolumeId: volumeID,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		snapshotID := createSnapshotResp.VolumeSnapshot.Metadata.Id

		By("ensuring the snapshot carries its finalizer and the parent image does not")
		Eventually(ctx, func() []string {
			snapshot := &api.Snapshot{}
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(snapshotID))
			Expect(json.Unmarshal(oMap[snapshotID], snapshot)).To(Succeed())
			return snapshot.Finalizers
		}).Should(ContainElement("snapshot"))
		Consistently(ctx, func() []string {
			image := &api.Image{}
			oMap, err := ioctx.GetOmapValues(omap.NameImages, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volumeID))
			Expect(json.Unmarshal(oMap[volumeID], image)).To(Succeed())
			return image.Finalizers
		}).ShouldNot(ContainElement(HavePrefix("snapshot/")))

		By("deleting the volume")
		_, err = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: volumeID,
		})
		Expect(err).NotTo(HaveOccurred())

		By("ensuring the parent image has been deleted from the image store")
		Eventually(ctx, func() map[string][]byte {
			oMap, err := ioctx.GetOmapValues(omap.NameImages, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			return oMap
		}).ShouldNot(HaveKey(volumeID))

		By("deleting the volume snapshot")
		_, err = volumeClient.DeleteVolumeSnapshot(ctx, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: snapshotID,
		})
		Expect(err).NotTo(HaveOccurred())

		By("ensuring the snapshot has been deleted from the snapshot store")
		Eventually(ctx, func() map[string][]byte {
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			return oMap
		}).ShouldNot(HaveKey(snapshotID))

		By("ensuring the volume has been deleted from the volume store")
		Eventually(ctx, func() map[string][]byte {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			return oMap
		}).ShouldNot(HaveKey(volumeID))
	})
})
