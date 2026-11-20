// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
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
)

var _ = Describe("Delete Volume", func() {
	It("should delete a volume", func(ctx SpecContext) {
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

		By("ensure the correct volume has been created inside the ceph cluster")
		volume := &api.Volume{}
		Eventually(func() *api.Volume {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", createResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).To(HaveKey(createResp.Volume.Metadata.Id))
			Expect(json.Unmarshal(oMap[createResp.Volume.Metadata.Id], volume)).NotTo(HaveOccurred())
			return volume
		}).Should(SatisfyAll(
			HaveField("Metadata.ID", Equal(createResp.Volume.Metadata.Id)),
			HaveField("Status.State", Equal(api.VolumeStateAvailable)),
			HaveField("Status.Access", SatisfyAll(
				HaveField("Monitors", cephMonitors),
				HaveField("Handle", fmt.Sprintf("%s/%s%s", cephPoolname, controllers.ImageRBDIDPrefix, createResp.Volume.Metadata.Id)),
				HaveField("User", strings.TrimPrefix(cephClientname, "client.")),
				HaveField("UserKey", Not(BeEmpty())),
			)),
			HaveField("Status.VolumeEncryption", Equal(api.VolumeEncryptionState(""))),
		))

		By("deleting a volume")
		Eventually(func() error {
			_, err = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{
				VolumeId: createResp.Volume.Metadata.Id,
			})
			return err
		}).ShouldNot(HaveOccurred())

		By("listing volume with volume ID to check volume deleted")
		Eventually(func() {
			resp, err := volumeClient.ListVolumes(ctx, &iriv1alpha1.ListVolumesRequest{
				Filter: &iriv1alpha1.VolumeFilter{
					Id: createResp.Volume.Metadata.Id,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Volumes).To(BeEmpty())
		})

		By("ensuring the image has been deleted inside the ceph cluster")
		Eventually(func() {
			oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", createResp.Volume.Metadata.Id, 10)
			Expect(err).NotTo(HaveOccurred())
			Expect(oMap).NotTo(HaveKey(createResp.Volume.Metadata.Id))
		})
	})

	It("should delete the image of a volume without image reference", func(ctx SpecContext) {
		volumeID := createVolumeWithoutImageRef(ctx)

		By("deleting the volume")
		_, err := volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{VolumeId: volumeID})
		Expect(err).NotTo(HaveOccurred())

		By("ensuring the volume, the image and the RBD image are deleted")
		Eventually(ctx, func() *api.Volume {
			return volumeFromOmap(volumeID)
		}).Should(BeNil())
		Eventually(ctx, func() map[string][]byte {
			oMap, err := ioctx.GetOmapValues(omap.NameImages, "", volumeID, 10)
			Expect(err).NotTo(HaveOccurred())
			return oMap
		}).ShouldNot(HaveKey(volumeID))
		Eventually(ctx, func() error {
			img, err := librbd.OpenImage(ioctx, controllers.ImageRBDIDPrefix+volumeID, librbd.NoSnapshot)
			if err == nil {
				_ = img.Close()
			}
			return err
		}).Should(MatchError(librbd.ErrNotFound))
	})
})

func volumeFromOmap(id string) *api.Volume {
	GinkgoHelper()
	oMap, err := ioctx.GetOmapValues(omap.NameVolumes, "", id, 10)
	Expect(err).NotTo(HaveOccurred())
	if _, ok := oMap[id]; !ok {
		return nil
	}
	volume := &api.Volume{}
	Expect(json.Unmarshal(oMap[id], volume)).To(Succeed())
	return volume
}

// createVolumeWithoutImageRef creates an available volume and clears its
// image reference directly in the omap. This reproduces a failed write of
// the reference after the image was created.
func createVolumeWithoutImageRef(ctx context.Context) string {
	GinkgoHelper()
	By("creating a volume")
	resp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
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
	volumeID := resp.Volume.Metadata.Id
	DeferCleanup(func(ctx context.Context) {
		_, _ = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{VolumeId: volumeID})
	})

	Eventually(ctx, func() *api.Volume {
		return volumeFromOmap(volumeID)
	}).Should(SatisfyAll(
		Not(BeNil()),
		HaveField("Status.State", Equal(api.VolumeStateAvailable)),
		HaveField("Status.ImageRef", Equal(volumeID)),
	))

	By("clearing the image reference of the volume in the omap")
	volume := volumeFromOmap(volumeID)
	volume.Status.ImageRef = ""
	data, err := json.Marshal(volume)
	Expect(err).NotTo(HaveOccurred())
	Expect(ioctx.SetOmap(omap.NameVolumes, map[string][]byte{volumeID: data})).To(Succeed())
	return volumeID
}
