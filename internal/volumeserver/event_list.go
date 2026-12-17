// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package volumeserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/utils"
	irievent "github.com/ironcore-dev/ironcore/iri/apis/event/v1alpha1"
	iri "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/eventutils/recorder"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	"k8s.io/apimachinery/pkg/labels"
)

// filterEvents returns the events matching filter as events of the volumes
// the images back. The image controller records events against image
// metadata, which has none of the IRI labels and annotations; those are on the
// volume. Volume images share the ID of their volume. Events of images without
// a volume (e.g. OS base images) are dropped, so that every returned event can
// be converted to an IRI event.
//
// The time range is checked before the volume lookup, so that only the events
// in range need one. The volumepoollet always polls with a time range.
func (s *Server) filterEvents(ctx context.Context, log logr.Logger, events []*recorder.Event, filter *iri.EventFilter) []*recorder.Event {
	if filter == nil {
		filter = &iri.EventFilter{}
	}

	var (
		res     []*recorder.Event
		sel     = labels.SelectorFromSet(filter.LabelSelector)
		volumes = map[string]*api.Volume{} // nil if the image has no volume
	)
	for _, iriEvent := range events {
		if filter.EventsFromTime > 0 && filter.EventsToTime > 0 {
			if iriEvent.EventTime < filter.EventsFromTime || iriEvent.EventTime > filter.EventsToTime {
				continue
			}
		}

		id := iriEvent.InvolvedObjectMeta.ID
		volume, ok := volumes[id]
		if !ok {
			volume = s.getEventVolume(ctx, log, id)
			volumes[id] = volume
		}
		if volume == nil {
			continue
		}

		originLabel, err := apiutils.GetLabelsAnnotation(volume.Metadata, api.LabelsAnnotation)
		if err != nil {
			log.V(1).Info("Failed to get Labels from iriEvent")
			continue
		}

		if !sel.Matches(labels.Set(originLabel)) {
			continue
		}

		// The event store returns shared pointers, so don't modify the event.
		volumeEvent := *iriEvent
		volumeEvent.InvolvedObjectMeta = volume.Metadata
		res = append(res, &volumeEvent)
	}
	return res
}

// getEventVolume returns the volume of the image with the given ID, or nil if
// there is none.
func (s *Server) getEventVolume(ctx context.Context, log logr.Logger, id string) *api.Volume {
	volume, err := s.volumeStore.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.V(1).Info("Failed to get volume of event", "id", id, "error", err.Error())
		}
		return nil
	}
	if !api.IsObjectManagedBy(volume, api.VolumeManager) {
		return nil
	}
	return volume
}

func (s *Server) convertEventToIriEvent(events []*recorder.Event) ([]*irievent.Event, error) {
	var res []*irievent.Event

	for _, event := range events {
		metadata, err := api.GetObjectMetadata(event.InvolvedObjectMeta)
		if err != nil {
			return nil, fmt.Errorf("failed to get object metadata: %w", err)
		}
		res = append(res, &irievent.Event{
			Spec: &irievent.EventSpec{
				InvolvedObjectMeta: metadata,
				Reason:             event.Reason,
				Message:            event.Message,
				Type:               event.Type,
				Action:             event.Action,
				EventTime:          event.EventTime,
			},
		})
	}
	return res, nil
}

func (s *Server) ListEvents(ctx context.Context, req *iri.ListEventsRequest) (*iri.ListEventsResponse, error) {
	log := s.loggerFrom(ctx)

	events := s.volumeEventStore.ListEvents()
	filteredEvents := s.filterEvents(ctx, log, events, req.Filter)
	iriEvents, err := s.convertEventToIriEvent(filteredEvents)
	if err != nil {
		return nil, utils.ConvertInternalErrorToGRPC(err)
	}

	return &iri.ListEventsResponse{
		Events: iriEvents,
	}, nil
}
