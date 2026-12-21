// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"time"

	librbd "github.com/ceph/go-ceph/rbd"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/controllers"
	"github.com/ironcore-dev/ceph-provider/internal/omap"
	metav1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iriv1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Restore Volume", func() {
	const volumeSize = 1024 * 1024 * 1024

	getVolume := func(id string) *api.Volume {
		GinkgoHelper()
		oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", id, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(oMap).To(HaveKey(id))
		volume := &api.Volume{}
		Expect(json.Unmarshal(oMap[id], volume)).To(Succeed())
		return volume
	}

	// getImage returns nil if the image record does not exist (yet).
	getImage := func(id string) *api.Image {
		GinkgoHelper()
		oMap, err := ioctx.GetOmapValues(omap.NameImages, "", id, 10)
		Expect(err).NotTo(HaveOccurred())
		if _, ok := oMap[id]; !ok {
			return nil
		}
		image := &api.Image{}
		Expect(json.Unmarshal(oMap[id], image)).To(Succeed())
		return image
	}

	hasSnapshot := func(id string) bool {
		GinkgoHelper()
		oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", id, 10)
		Expect(err).NotTo(HaveOccurred())
		_, ok := oMap[id]
		return ok
	}

	deleteVolumeOnCleanup := func(id string) {
		DeferCleanup(func(ctx context.Context) {
			_, _ = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{VolumeId: id})
		})
	}

	createVolume := func(ctx context.Context, snapshotID string) string {
		GinkgoHelper()
		spec := &iriv1alpha1.VolumeSpec{
			Class: "foo",
			Resources: &iriv1alpha1.VolumeResources{
				StorageBytes: volumeSize,
			},
		}
		if snapshotID != "" {
			spec.VolumeDataSource = &iriv1alpha1.VolumeDataSource{
				SnapshotDataSource: &iriv1alpha1.SnapshotDataSource{SnapshotId: snapshotID},
			}
		}
		resp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec:     spec,
			},
		})
		Expect(err).NotTo(HaveOccurred())
		deleteVolumeOnCleanup(resp.Volume.Metadata.Id)
		return resp.Volume.Metadata.Id
	}

	createSourceSnapshot := func(ctx context.Context, data []byte) (string, string) {
		GinkgoHelper()
		By("creating a source volume")
		sourceVolumeID := createVolume(ctx, "")
		Eventually(ctx, func() *api.Volume {
			return getVolume(sourceVolumeID)
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("writing data to the source volume")
		srcImg, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+sourceVolumeID, librbd.NoSnapshot)
		Expect(err).NotTo(HaveOccurred())
		_, err = srcImg.WriteAt(data, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(srcImg.Close()).To(Succeed())

		By("creating a volume snapshot")
		resp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec:     &iriv1alpha1.VolumeSnapshotSpec{VolumeId: sourceVolumeID},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		snapshotID := resp.VolumeSnapshot.Metadata.Id
		DeferCleanup(func(ctx context.Context) {
			_, _ = volumeClient.DeleteVolumeSnapshot(ctx, &iriv1alpha1.DeleteVolumeSnapshotRequest{VolumeSnapshotId: snapshotID})
		})

		Eventually(ctx, func() *api.Snapshot {
			oMap, err := ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(snapshotID))
			snapshot := &api.Snapshot{}
			Expect(json.Unmarshal(oMap[snapshotID], snapshot)).To(Succeed())
			return snapshot
		}).Should(HaveField("Status.State", Equal(api.SnapshotStateReady)))
		return sourceVolumeID, snapshotID
	}

	It("should keep a restored volume and its data after the source snapshot is deleted", func(ctx SpecContext) {
		data := []byte("data written to the source volume")
		_, snapshotID := createSourceSnapshot(ctx, data)

		By("restoring a volume from the snapshot")
		volumeID := createVolume(ctx, snapshotID)
		Eventually(ctx, func() *api.Volume {
			return getVolume(volumeID)
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("deleting the source snapshot")
		_, err := volumeClient.DeleteVolumeSnapshot(ctx, &iriv1alpha1.DeleteVolumeSnapshotRequest{VolumeSnapshotId: snapshotID})
		Expect(err).NotTo(HaveOccurred())
		Eventually(ctx, func() bool {
			return hasSnapshot(snapshotID)
		}).Should(BeFalse())

		By("ensuring the restored volume stays available and its image keeps the snapshot source")
		Consistently(ctx, func() *api.Volume {
			return getVolume(volumeID)
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))
		Expect(getImage(volumeID).Spec.SnapshotSource).To(HaveValue(Equal(snapshotID)))

		By("ensuring the restored RBD image is flattened and keeps the snapshot data")
		volImg, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(volImg.Close)
		_, err = volImg.GetParent()
		Expect(err).To(MatchError(librbd.ErrNotFound))
		readData := make([]byte, len(data))
		_, err = volImg.ReadAt(readData, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(readData).To(Equal(data))
	})

	It("should not create an empty volume if the source snapshot is deleted before the clone", func(ctx SpecContext) {
		sourceVolumeID, snapshotID := createSourceSnapshot(ctx, []byte("data written to the source volume"))

		By("removing the source image record from the omap")
		oMap, err := ioctx.GetOmapValues(omap.NameImages, "", sourceVolumeID, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(oMap).To(HaveKey(sourceVolumeID))
		sourceImageData := oMap[sourceVolumeID]
		Expect(ioctx.RmOmapKeys(omap.NameImages, []string{sourceVolumeID})).To(Succeed())
		restored := false
		restoreSourceImage := func() {
			GinkgoHelper()
			if !restored {
				Expect(ioctx.SetOmap(omap.NameImages, map[string][]byte{sourceVolumeID: sourceImageData})).To(Succeed())
				restored = true
			}
		}
		DeferCleanup(restoreSourceImage)

		By("restoring a volume from the snapshot")
		volumeID := createVolume(ctx, snapshotID)

		By("ensuring the restored image is pending and not cloned")
		Eventually(ctx, func() *api.Image {
			return getImage(volumeID)
		}).Should(SatisfyAll(
			Not(BeNil()),
			HaveField("Spec.SnapshotSource", HaveValue(Equal(snapshotID))),
			HaveField("Status.State", Equal(api.ImageStatePending)),
		))
		// Let the image controller fail a few times so its retry backoff
		// exceeds the time until the snapshot is marked as deleted.
		time.Sleep(3 * time.Second)
		_, err = librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
		Expect(err).To(MatchError(librbd.ErrNotFound))

		By("putting the source image record back and deleting the snapshot")
		restoreSourceImage()
		_, err = volumeClient.DeleteVolumeSnapshot(ctx, &iriv1alpha1.DeleteVolumeSnapshotRequest{VolumeSnapshotId: snapshotID})
		Expect(err).NotTo(HaveOccurred())
		Eventually(ctx, func() bool {
			return hasSnapshot(snapshotID)
		}).Should(BeFalse())

		// Removing the last snapshot finalizer deletes the record without a
		// watch event, so trigger a volume reconcile with a volume update.
		By("expanding the restored volume to trigger a reconcile")
		_, err = volumeClient.ExpandVolume(ctx, &iriv1alpha1.ExpandVolumeRequest{
			VolumeId: volumeID,
			Resources: &iriv1alpha1.VolumeResources{
				StorageBytes: 2 * volumeSize,
			},
		})
		Expect(err).NotTo(HaveOccurred())

		By("ensuring the restored volume does not become available with an empty image")
		Consistently(ctx, func() *api.Volume {
			return getVolume(volumeID)
		}, "5s").ShouldNot(HaveField("Status.State", Equal(api.VolumeStateAvailable)))
		Expect(getImage(volumeID)).To(SatisfyAll(
			HaveField("Spec.SnapshotSource", HaveValue(Equal(snapshotID))),
			HaveField("Status.State", Equal(api.ImageStatePending)),
		))
		_, err = librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
		Expect(err).To(MatchError(librbd.ErrNotFound))
	})

	It("should release the source snapshot if a failed clone left no image", func(ctx SpecContext) {
		sourceVolumeID, snapshotID := createSourceSnapshot(ctx, []byte("data written to the source volume"))

		By("removing the source image record from the omap to block the clone")
		oMap, err := ioctx.GetOmapValues(omap.NameImages, "", sourceVolumeID, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(oMap).To(HaveKey(sourceVolumeID))
		sourceImageData := oMap[sourceVolumeID]
		Expect(ioctx.RmOmapKeys(omap.NameImages, []string{sourceVolumeID})).To(Succeed())
		restored := false
		restoreSourceImage := func() {
			GinkgoHelper()
			if !restored {
				Expect(ioctx.SetOmap(omap.NameImages, map[string][]byte{sourceVolumeID: sourceImageData})).To(Succeed())
				restored = true
			}
		}
		DeferCleanup(restoreSourceImage)

		By("restoring a volume from the snapshot")
		volumeID := createVolume(ctx, snapshotID)
		Eventually(ctx, func() *api.Image {
			return getImage(volumeID)
		}).Should(SatisfyAll(
			Not(BeNil()),
			HaveField("Spec.SnapshotSource", HaveValue(Equal(snapshotID))),
			HaveField("Status.State", Equal(api.ImageStatePending)),
		))
		_, err = librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
		Expect(err).To(MatchError(librbd.ErrNotFound))

		// Simulate a failed clone attempt followed by a deletion request
		By("adding the image finalizer to the snapshot and marking it as deleting")
		oMap, err = ioctx.GetOmapValues(omap.NameSnapshots, "", snapshotID, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(oMap).To(HaveKey(snapshotID))
		snapshot := &api.Snapshot{}
		Expect(json.Unmarshal(oMap[snapshotID], snapshot)).To(Succeed())
		now := time.Now()
		snapshot.DeletedAt = &now
		snapshot.Finalizers = append(snapshot.Finalizers, "image/"+volumeID)
		data, err := json.Marshal(snapshot)
		Expect(err).NotTo(HaveOccurred())
		Expect(ioctx.SetOmap(omap.NameSnapshots, map[string][]byte{snapshotID: data})).To(Succeed())
		restoreSourceImage()

		By("ensuring the snapshot deletion finishes")
		Eventually(ctx, func() bool {
			return hasSnapshot(snapshotID)
		}).Should(BeFalse())

		By("ensuring the restored volume does not become available with an empty image")
		Expect(getVolume(volumeID)).NotTo(HaveField("Status.State", Equal(api.VolumeStateAvailable)))
		Expect(getImage(volumeID)).To(SatisfyAll(
			HaveField("Spec.SnapshotSource", HaveValue(Equal(snapshotID))),
			HaveField("Status.State", Equal(api.ImageStatePending)),
		))
		_, err = librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
		Expect(err).To(MatchError(librbd.ErrNotFound))
	})
})
