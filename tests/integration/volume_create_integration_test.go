// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"strings"

	librbd "github.com/ceph/go-ceph/rbd"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/controllers"
	"github.com/ironcore-dev/ceph-provider/internal/omap"
	metav1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iriv1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/resource"
)

var _ = Describe("Create Volume", func() {
	It("should create a volume", func(ctx SpecContext) {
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

		By("ensuring the correct creation response")
		Expect(createResp).Should(SatisfyAll(
			HaveField("Volume.Metadata.Id", Not(BeEmpty())),
			HaveField("Volume.Spec.VolumeDataSource", BeNil()),
			HaveField("Volume.Spec.Class", Equal("foo")),
			HaveField("Volume.Spec.Resources.StorageBytes", Equal(int64(1024*1024*1024))),
			HaveField("Volume.Spec.Encryption", BeNil()),
			HaveField("Volume.Status.State", Equal(iriv1alpha1.VolumeState_VOLUME_PENDING)),
			HaveField("Volume.Status.Access", BeNil()),
		))

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: createResp.Volume.Metadata.Id,
		})

		By("ensuring the correct volume has been created inside the ceph cluster")
		volume := &api.Volume{}
		Eventually(ctx, func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", createResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(createResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[createResp.Volume.Metadata.Id], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(createResp.Volume.Metadata.Id)),
			HaveField("Metadata.Labels", HaveKeyWithValue(api.ClassLabel, "foo")),
			HaveField("Spec.Source.OSImage", BeNil()),
			HaveField("Spec.Source.Snapshot", BeNil()),
			HaveField("Spec.Size", Equal(uint64(1024*1024*1024))),
			HaveField("Spec.Limits", SatisfyAll(
				HaveKeyWithValue(api.IOPSBurstDurationLimit, int64(15)),
				HaveKeyWithValue(api.WriteIOPSLimit, int64(15000)),
				HaveKeyWithValue(api.ReadBPSLimit, int64(262144000)),
				HaveKeyWithValue(api.BPSLimit, int64(262144000)),
				HaveKeyWithValue(api.ReadIOPSLimit, int64(15000)),
				HaveKeyWithValue(api.WriteBPSLimit, int64(262144000)),
				HaveKeyWithValue(api.BPSBurstDurationLimit, int64(15)),
				HaveKeyWithValue(api.IOPSLimit, int64(15000)),
			)),
			HaveField("Spec.VolumeEncryption.Type", Equal(api.VolumeEncryptionType(""))),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
			HaveField("Status.Access", SatisfyAll(
				HaveField("Monitors", cephMonitors),
				HaveField("Handle", fmt.Sprintf("%s/%s%s", cephPoolname, controllers.ImageRBDIDPrefix, createResp.Volume.Metadata.Id)),
				HaveField("User", strings.TrimPrefix(cephClientname, "client.")),
				HaveField("UserKey", Not(BeEmpty())),
			)),
			HaveField("Status.VolumeEncryption", Equal(api.VolumeEncryptionState(""))),
		))

		By("ensuring volume is in available state and other state fields have been updated")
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
			HaveField("Resources.StorageBytes", Equal(resource.NewQuantity(1024*1024*1024, resource.BinarySI).Value())),
			HaveField("Access", SatisfyAll(
				HaveField("Driver", "ceph"),
				HaveField("Handle", volume.Status.Access.WWN),
				HaveField("Attributes", SatisfyAll(
					HaveKeyWithValue("monitors", volume.Status.Access.Monitors),
					HaveKeyWithValue("image", volume.Status.Access.Handle),
				)),
				HaveField("SecretData", SatisfyAll(
					HaveKeyWithValue("userID", []byte(volume.Status.Access.User)),
					HaveKeyWithValue("userKey", []byte(volume.Status.Access.UserKey)),
				)),
			)),
		))
	})

	It("should create an encrypted volume", func(ctx SpecContext) {
		By("creating a volume with encryption key")
		createResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "foo-enc",
				},
				Spec: &iriv1alpha1.VolumeSpec{
					Class: "foo",
					Resources: &iriv1alpha1.VolumeResources{
						StorageBytes: 1024 * 1024 * 1024,
					},
					Encryption: &iriv1alpha1.EncryptionSpec{
						SecretData: map[string][]byte{
							"encryptionKey": []byte("abcjdkekakakakakakakkadfkkasfdks"),
						},
					},
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		By("ensuring the correct creation response")
		Expect(createResp).Should(SatisfyAll(
			HaveField("Volume.Metadata.Id", Not(BeEmpty())),
			HaveField("Volume.Spec.VolumeDataSource", BeNil()),
			HaveField("Volume.Spec.Class", Equal("foo")),
			HaveField("Volume.Spec.Resources.StorageBytes", Equal(int64(1024*1024*1024))),
			HaveField("Volume.Spec.Encryption", BeNil()),
			HaveField("Volume.Status.State", Equal(iriv1alpha1.VolumeState_VOLUME_PENDING)),
			HaveField("Volume.Status.Access", BeNil()),
		))

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: createResp.Volume.Metadata.Id,
		})

		By("ensuring the correct volume has been created inside the ceph cluster with encryption header")
		volume := &api.Volume{}
		Eventually(ctx, func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", createResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(createResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[createResp.Volume.Metadata.Id], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(createResp.Volume.Metadata.Id)),
			HaveField("Metadata.Labels", HaveKeyWithValue(api.ClassLabel, "foo")),
			HaveField("Spec.Source.OSImage", BeNil()),
			HaveField("Spec.Source.Snapshot", BeNil()),
			HaveField("Spec.Size", Equal(uint64(1024*1024*1024))),
			HaveField("Spec.Limits", SatisfyAll(
				HaveKeyWithValue(api.IOPSBurstDurationLimit, int64(15)),
				HaveKeyWithValue(api.WriteIOPSLimit, int64(15000)),
				HaveKeyWithValue(api.ReadBPSLimit, int64(262144000)),
				HaveKeyWithValue(api.BPSLimit, int64(262144000)),
				HaveKeyWithValue(api.ReadIOPSLimit, int64(15000)),
				HaveKeyWithValue(api.WriteBPSLimit, int64(262144000)),
				HaveKeyWithValue(api.BPSBurstDurationLimit, int64(15)),
				HaveKeyWithValue(api.IOPSLimit, int64(15000)),
			)),
			HaveField("Spec.VolumeEncryption.Type", api.VolumeEncryptionTypeEncrypted),
			HaveField("Spec.VolumeEncryption.EncryptedPassphrase", Not(BeEmpty())),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
			HaveField("Status.Access", SatisfyAll(
				HaveField("Monitors", cephMonitors),
				HaveField("Handle", fmt.Sprintf("%s/%s%s", cephPoolname, controllers.ImageRBDIDPrefix, createResp.Volume.Metadata.Id)),
				HaveField("User", strings.TrimPrefix(cephClientname, "client.")),
				HaveField("UserKey", Not(BeEmpty())),
			)),
			HaveField("Status.VolumeEncryption", api.VolumeEncryptionStateHeaderSet),
		))

		By("ensuring volume is in available state and other state fields have been updated")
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
			HaveField("Access", SatisfyAll(
				HaveField("Driver", "ceph"),
				HaveField("Handle", volume.Status.Access.WWN),
				HaveField("Attributes", SatisfyAll(
					HaveKeyWithValue("monitors", volume.Status.Access.Monitors),
					HaveKeyWithValue("image", volume.Status.Access.Handle),
				)),
				HaveField("SecretData", SatisfyAll(
					HaveKeyWithValue("userID", []byte(volume.Status.Access.User)),
					HaveKeyWithValue("userKey", []byte(volume.Status.Access.UserKey)),
				)),
			)),
		))
	})

	It("should create a volume with snapshot data source", func(ctx SpecContext) {
		By("creating a source volume")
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

		By("ensuring volume has been created inside the ceph cluster")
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

		DeferCleanup(volumeClient.DeleteVolumeSnapshot, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: snapshotID,
		})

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

		By("creating a volume with snapshot data source")
		volCreateResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "foo",
				},
				Spec: &iriv1alpha1.VolumeSpec{
					Class: "foo",
					Resources: &iriv1alpha1.VolumeResources{
						StorageBytes: 1024 * 1024 * 1024,
					},
					VolumeDataSource: &iriv1alpha1.VolumeDataSource{
						SnapshotDataSource: &iriv1alpha1.SnapshotDataSource{
							SnapshotId: snapshotID,
						},
					},
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: volCreateResp.Volume.Metadata.Id,
		})

		By("ensuring volume has been created inside the ceph cluster")
		restoredVolume := &api.Volume{}
		Eventually(ctx, func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volCreateResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volCreateResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[volCreateResp.Volume.Metadata.Id], restoredVolume)).NotTo(HaveOccurred())
			return restoredVolume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(volCreateResp.Volume.Metadata.Id)),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
		))

		By("ensuring volume is in available state")
		Eventually(func() *iriv1alpha1.VolumeStatus {
			resp, err := volumeClient.ListVolumes(ctx, &iriv1alpha1.ListVolumesRequest{
				Filter: &iriv1alpha1.VolumeFilter{
					Id: volCreateResp.Volume.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Volumes).NotTo(BeEmpty())
			return resp.Volumes[0].Status
		}).Should(SatisfyAll(
			HaveField("State", Equal(iriv1alpha1.VolumeState_VOLUME_AVAILABLE)),
		))
	})

	It("should create an encrypted volume with snapshot data source", func(ctx SpecContext) {
		By("creating a source volume")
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

		By("ensuring source volume is in available state")
		Eventually(func() *iriv1alpha1.VolumeStatus {
			resp, err := volumeClient.ListVolumes(ctx, &iriv1alpha1.ListVolumesRequest{
				Filter: &iriv1alpha1.VolumeFilter{
					Id: createResp.Volume.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Volumes).NotTo(BeEmpty())
			return resp.Volumes[0].Status
		}).Should(HaveField("State", Equal(iriv1alpha1.VolumeState_VOLUME_AVAILABLE)))

		By("writing data to the source volume")
		data := []byte("data written to the source volume")
		srcImg, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+createResp.Volume.Metadata.Id, librbd.NoSnapshot)
		Expect(err).NotTo(HaveOccurred())
		_, err = srcImg.WriteAt(data, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(srcImg.Close()).To(Succeed())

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

		DeferCleanup(volumeClient.DeleteVolumeSnapshot, &iriv1alpha1.DeleteVolumeSnapshotRequest{
			VolumeSnapshotId: snapshotID,
		})

		By("ensuring volume snapshot is in ready state")
		Eventually(func() *iriv1alpha1.VolumeSnapshotStatus {
			resp, err := volumeClient.ListVolumeSnapshots(ctx, &iriv1alpha1.ListVolumeSnapshotsRequest{
				Filter: &iriv1alpha1.VolumeSnapshotFilter{
					Id: snapshotID,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.VolumeSnapshots).To(HaveLen(1))
			return resp.VolumeSnapshots[0].Status
		}).Should(HaveField("State", Equal(iriv1alpha1.VolumeSnapshotState_VOLUME_SNAPSHOT_READY)))

		By("creating an encrypted volume with snapshot data source")
		passphrase := []byte("encrypted-volume-from-snapshot-passphrase")
		volCreateResp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{
					Id: "foo",
				},
				Spec: &iriv1alpha1.VolumeSpec{
					Class: "foo",
					Resources: &iriv1alpha1.VolumeResources{
						StorageBytes: 1024 * 1024 * 1024,
					},
					VolumeDataSource: &iriv1alpha1.VolumeDataSource{
						SnapshotDataSource: &iriv1alpha1.SnapshotDataSource{
							SnapshotId: snapshotID,
						},
					},
					Encryption: &iriv1alpha1.EncryptionSpec{
						SecretData: map[string][]byte{
							"encryptionKey": passphrase,
						},
					},
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(volumeClient.DeleteVolume, &iriv1alpha1.DeleteVolumeRequest{
			VolumeId: volCreateResp.Volume.Metadata.Id,
		})

		By("ensuring volume has been created inside the ceph cluster with encryption header")
		Eventually(ctx, func() *api.Volume {
			restoredVolume := &api.Volume{}
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", volCreateResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(volCreateResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[volCreateResp.Volume.Metadata.Id], restoredVolume)).NotTo(HaveOccurred())
			return restoredVolume
		}).Should(SatisfyAll(
			HaveField("Spec.Source.Snapshot", HaveValue(Equal(snapshotID))),
			HaveField("Spec.VolumeEncryption.Type", api.VolumeEncryptionTypeEncrypted),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
			HaveField("Status.VolumeEncryption", api.VolumeEncryptionStateHeaderSet),
		))

		By("ensuring volume is in available state")
		Eventually(func() *iriv1alpha1.VolumeStatus {
			resp, err := volumeClient.ListVolumes(ctx, &iriv1alpha1.ListVolumesRequest{
				Filter: &iriv1alpha1.VolumeFilter{
					Id: volCreateResp.Volume.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Volumes).NotTo(BeEmpty())
			return resp.Volumes[0].Status
		}).Should(HaveField("State", Equal(iriv1alpha1.VolumeState_VOLUME_AVAILABLE)))

		By("reading the source data from the volume with the passphrase")
		volImg, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volCreateResp.Volume.Metadata.Id, librbd.NoSnapshot)
		Expect(err).NotTo(HaveOccurred())
		Expect(volImg.EncryptionLoad(librbd.EncryptionOptionsLUKS2{
			Alg:        librbd.EncryptionAlgorithmAES256,
			Passphrase: passphrase,
		})).To(Succeed())
		readData := make([]byte, len(data))
		_, err = volImg.ReadAt(readData, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(readData).To(Equal(data))

		By("writing data to the volume with the passphrase and reading it back after reopening")
		writtenData := []byte("data written to the encrypted volume")
		_, err = volImg.WriteAt(writtenData, 4096)
		Expect(err).NotTo(HaveOccurred())
		Expect(volImg.Close()).To(Succeed())
		reopenedImg, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volCreateResp.Volume.Metadata.Id, librbd.NoSnapshot)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reopenedImg.Close)
		Expect(reopenedImg.EncryptionLoad(librbd.EncryptionOptionsLUKS2{
			Alg:        librbd.EncryptionAlgorithmAES256,
			Passphrase: passphrase,
		})).To(Succeed())
		readWrittenData := make([]byte, len(writtenData))
		_, err = reopenedImg.ReadAt(readWrittenData, 4096)
		Expect(err).NotTo(HaveOccurred())
		Expect(readWrittenData).To(Equal(writtenData))
		_, err = reopenedImg.ReadAt(readData, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(readData).To(Equal(data))
	})
})
