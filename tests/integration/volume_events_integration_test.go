// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"

	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/omap"
	irievent "github.com/ironcore-dev/ironcore/iri/apis/event/v1alpha1"
	metav1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iriv1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
)

var _ = Describe("Volume Events", func() {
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

	createVolume := func(ctx context.Context, labels map[string]string, snapshotID string) string {
		GinkgoHelper()
		spec := &iriv1alpha1.VolumeSpec{
			Class:     "foo",
			Resources: &iriv1alpha1.VolumeResources{StorageBytes: volumeSize},
		}
		if snapshotID != "" {
			spec.VolumeDataSource = &iriv1alpha1.VolumeDataSource{
				SnapshotDataSource: &iriv1alpha1.SnapshotDataSource{SnapshotId: snapshotID},
			}
		}
		resp, err := volumeClient.CreateVolume(ctx, &iriv1alpha1.CreateVolumeRequest{
			Volume: &iriv1alpha1.Volume{
				Metadata: &metav1alpha1.ObjectMetadata{Labels: labels},
				Spec:     spec,
			},
		})
		Expect(err).NotTo(HaveOccurred())
		id := resp.Volume.Metadata.Id
		DeferCleanup(func(ctx context.Context) {
			_, _ = volumeClient.DeleteVolume(ctx, &iriv1alpha1.DeleteVolumeRequest{VolumeId: id})
		})
		return id
	}

	// listEvents must be polled: the test event store keeps events only for a
	// short TTL and a small maximum number of events.
	listEvents := func(ctx context.Context, labels map[string]string) []*irievent.Event {
		GinkgoHelper()
		req := &iriv1alpha1.ListEventsRequest{}
		if labels != nil {
			req.Filter = &iriv1alpha1.EventFilter{LabelSelector: labels}
		}
		resp, err := volumeClient.ListEvents(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		return resp.Events
	}

	haveVolumeEvent := func(volumeID string, labels map[string]string, eventType, reason, action string) OmegaMatcher {
		return ContainElement(HaveField("Spec", SatisfyAll(
			HaveField("InvolvedObjectMeta.Id", Equal(volumeID)),
			HaveField("InvolvedObjectMeta.Labels", Equal(labels)),
			HaveField("Type", Equal(eventType)),
			HaveField("Reason", Equal(reason)),
			HaveField("Action", Equal(action)),
		)))
	}

	It("should record events for volume creation and expansion against the volume", func(ctx SpecContext) {
		labels := map[string]string{"volume-events-test": "create-expand"}

		By("creating a volume with labels")
		volumeID := createVolume(ctx, labels, "")

		By("expecting an EmptyImageCreationSucceeded event for the volume")
		Eventually(ctx, func() []*irievent.Event {
			return listEvents(ctx, labels)
		}).Should(haveVolumeEvent(volumeID, labels, corev1.EventTypeNormal, "EmptyImageCreationSucceeded", "CreateImage"))

		Eventually(ctx, func() *api.Volume {
			return getVolume(volumeID)
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("expanding the volume")
		_, err := volumeClient.ExpandVolume(ctx, &iriv1alpha1.ExpandVolumeRequest{
			VolumeId:  volumeID,
			Resources: &iriv1alpha1.VolumeResources{StorageBytes: 2 * volumeSize},
		})
		Expect(err).NotTo(HaveOccurred())

		By("expecting an UpdatedImageSizeSucceeded event for the volume")
		Eventually(ctx, func() []*irievent.Event {
			return listEvents(ctx, labels)
		}).Should(haveVolumeEvent(volumeID, labels, corev1.EventTypeNormal, "UpdatedImageSizeSucceeded", "ResizeImage"))

		By("expecting no events for other label selectors")
		Expect(listEvents(ctx, map[string]string{"volume-events-test": "other"})).To(BeEmpty())
	})

	It("should record events for restored volumes and keep ListEvents working", func(ctx SpecContext) {
		sourceLabels := map[string]string{"volume-events-test": "restore-source"}
		restoreLabels := map[string]string{"volume-events-test": "restore-target"}

		By("creating a source volume")
		sourceVolumeID := createVolume(ctx, sourceLabels, "")
		Eventually(ctx, func() *api.Volume {
			return getVolume(sourceVolumeID)
		}).Should(HaveField("Status.State", Equal(api.VolumeStateAvailable)))

		By("creating a volume snapshot")
		snapResp, err := volumeClient.CreateVolumeSnapshot(ctx, &iriv1alpha1.CreateVolumeSnapshotRequest{
			VolumeSnapshot: &iriv1alpha1.VolumeSnapshot{
				Metadata: &metav1alpha1.ObjectMetadata{},
				Spec:     &iriv1alpha1.VolumeSnapshotSpec{VolumeId: sourceVolumeID},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		snapshotID := snapResp.VolumeSnapshot.Metadata.Id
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

		By("restoring a volume from the snapshot")
		restoredVolumeID := createVolume(ctx, restoreLabels, snapshotID)

		By("expecting a CreateImageFromSnapshotSucceeded event for the restored volume")
		Eventually(ctx, func() []*irievent.Event {
			return listEvents(ctx, restoreLabels)
		}).Should(haveVolumeEvent(restoredVolumeID, restoreLabels, corev1.EventTypeNormal, "CreateImageFromSnapshotSucceeded", "CreateImageFromSnapshot"))

		By("expecting ListEvents without a filter to keep succeeding")
		// ListEvents fails as a whole if a single event lacks IRI metadata, e.g.
		// one recorded against an image instead of its volume.
		Consistently(ctx, func() error {
			_, err := volumeClient.ListEvents(ctx, &iriv1alpha1.ListEventsRequest{})
			return err
		}).Should(Succeed())
	})
})
