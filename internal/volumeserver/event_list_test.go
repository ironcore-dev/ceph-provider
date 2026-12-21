// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"github.com/ironcore-dev/ceph-provider/api"
	irimeta "github.com/ironcore-dev/ironcore/iri/apis/meta/v1alpha1"
	iri "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/eventutils/recorder"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
)

// newEventMetadata builds an apiutils.Metadata carrying the labels and annotations
// that api.GetObjectMetadata expects, so convertEventToIriEvent does not error out
// on a bare metadata value.
func newEventMetadata(id string) apiutils.Metadata {
	labelsJSON, err := json.Marshal(map[string]string{"foo": "bar"})
	Expect(err).NotTo(HaveOccurred())
	annotationsJSON, err := json.Marshal(map[string]string{})
	Expect(err).NotTo(HaveOccurred())

	return apiutils.Metadata{
		ID: id,
		Annotations: map[string]string{
			api.LabelsAnnotation:      string(labelsJSON),
			api.AnnotationsAnnotation: string(annotationsJSON),
		},
	}
}

var _ = Describe("convertEventToIriEvent", func() {
	var s *Server

	BeforeEach(func() {
		s = &Server{}
	})

	DescribeTable("propagates the recorded event fields to the IRI event",
		func(action string) {
			By("recording an event with the given action")
			event := &recorder.Event{
				InvolvedObjectMeta: newEventMetadata("img-1"),
				Type:               corev1.EventTypeNormal,
				Reason:             "EmptyImageCreationSucceeded",
				Action:             action,
				Message:            "Created empty image. bytes: 123",
				EventTime:          42,
			}

			By("converting the recorded event to an IRI event")
			iriEvents, err := s.convertEventToIriEvent([]*recorder.Event{event})
			Expect(err).NotTo(HaveOccurred())
			Expect(iriEvents).To(HaveLen(1))

			By("asserting the action and the remaining fields are propagated")
			Expect(iriEvents[0].Spec).To(SatisfyAll(
				HaveField("Action", Equal(action)),
				HaveField("Reason", Equal("EmptyImageCreationSucceeded")),
				HaveField("Message", Equal("Created empty image. bytes: 123")),
				HaveField("Type", Equal(corev1.EventTypeNormal)),
				HaveField("EventTime", Equal(int64(42))),
				HaveField("InvolvedObjectMeta.Id", Equal("img-1")),
			))
		},
		Entry("when the action is set", "CreateImage"),
		Entry("when the action is empty", ""),
	)
})

// fakeVolumeStore implements Get of the volume store and counts its calls.
type fakeVolumeStore struct {
	store.Store[*api.Volume]
	volumes map[string]*api.Volume
	gets    map[string]int
}

func (f *fakeVolumeStore) Get(_ context.Context, id string) (*api.Volume, error) {
	f.gets[id]++
	volume, ok := f.volumes[id]
	if !ok {
		return nil, fmt.Errorf("volume %q: %w", id, store.ErrNotFound)
	}
	return volume, nil
}

var _ = Describe("ListEvents", func() {
	var (
		volumes    *fakeVolumeStore
		eventStore *recorder.Store
		s          *Server
	)

	newVolume := func(id string, labels map[string]string) *api.Volume {
		volume := &api.Volume{Metadata: apiutils.Metadata{ID: id}}
		Expect(api.SetObjectMetadataFromMetadata(volume, &irimeta.ObjectMetadata{Id: id, Labels: labels})).To(Succeed())
		api.SetManagerLabel(volume, api.VolumeManager)
		return volume
	}

	BeforeEach(func() {
		volumes = &fakeVolumeStore{volumes: map[string]*api.Volume{}, gets: map[string]int{}}
		eventStore = recorder.NewEventStore(logr.Discard(), recorder.EventStoreOptions{MaxEvents: 10, TTL: time.Hour, ResyncInterval: time.Hour})
		s = &Server{volumeStore: volumes, volumeEventStore: eventStore}
	})

	It("reports image events as events of their volume and drops events of images without a volume", func(ctx SpecContext) {
		volumes.volumes["vol-1"] = newVolume("vol-1", map[string]string{"foo": "bar"})

		By("recording events against image metadata without IRI annotations")
		eventStore.Eventf(apiutils.Metadata{ID: "vol-1"}, corev1.EventTypeNormal, "EmptyImageCreationSucceeded", "CreateImage", "Created empty image")
		eventStore.Eventf(apiutils.Metadata{ID: "vol-1"}, corev1.EventTypeNormal, "SetImageLimitSucceeded", "SetImageLimits", "Image limits set")
		eventStore.Eventf(apiutils.Metadata{ID: "os-base-image"}, corev1.EventTypeNormal, "SomeReason", "SomeAction", "No volume")

		By("listing the events without a filter")
		resp, err := s.ListEvents(ctx, &iri.ListEventsRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Events).To(ConsistOf(
			HaveField("Spec", SatisfyAll(
				HaveField("InvolvedObjectMeta.Id", "vol-1"),
				HaveField("InvolvedObjectMeta.Labels", Equal(map[string]string{"foo": "bar"})),
				HaveField("Reason", "EmptyImageCreationSucceeded"),
			)),
			HaveField("Spec.Reason", "SetImageLimitSucceeded"),
		))

		By("expecting a single volume lookup per image")
		Expect(volumes.gets).To(Equal(map[string]int{"vol-1": 1, "os-base-image": 1}))

		By("listing the events with a label selector")
		resp, err = s.ListEvents(ctx, &iri.ListEventsRequest{Filter: &iri.EventFilter{LabelSelector: map[string]string{"foo": "other"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Events).To(BeEmpty())
	})

	It("only looks up the volumes of events within the requested time range", func(ctx SpecContext) {
		volumes.volumes["vol-1"] = newVolume("vol-1", map[string]string{"foo": "bar"})
		eventStore.Eventf(apiutils.Metadata{ID: "vol-1"}, corev1.EventTypeNormal, "EmptyImageCreationSucceeded", "CreateImage", "Created empty image")

		now := time.Now().Unix()
		resp, err := s.ListEvents(ctx, &iri.ListEventsRequest{Filter: &iri.EventFilter{EventsFromTime: now - 3600, EventsToTime: now - 60}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Events).To(BeEmpty())
		Expect(volumes.gets).To(BeEmpty())

		resp, err = s.ListEvents(ctx, &iri.ListEventsRequest{Filter: &iri.EventFilter{EventsFromTime: now - 60, EventsToTime: now + 60}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Events).To(ConsistOf(HaveField("Spec.InvolvedObjectMeta.Id", "vol-1")))
		Expect(volumes.gets).To(Equal(map[string]int{"vol-1": 1}))
	})
})
