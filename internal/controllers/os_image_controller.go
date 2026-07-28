// SPDX-FileCopyrightText: 2024 SAP SE or an SAP affiliate company and IronCore contributors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ceph/go-ceph/rados"
	librbd "github.com/ceph/go-ceph/rbd"
	"github.com/go-logr/logr"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/rater"
	ironcoreimage "github.com/ironcore-dev/ironcore-image"
	"github.com/ironcore-dev/ironcore-image/oci/image"
	apiutils "github.com/ironcore-dev/provider-utils/apiutils/api"
	"github.com/ironcore-dev/provider-utils/eventutils/event"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
)

type OSImageReconcilerOptions struct {
	Monitors            string
	Client              string
	Pool                string
	PopulatorBufferSize int64
	WorkerSize          int
}

func NewOSImageReconciler(
	log logr.Logger,
	conn *rados.Conn,
	osImageStore store.Store[*api.OSImage],
	imageStore store.Store[*api.Image],
	snapshotStore store.Store[*api.Snapshot],
	osImageEvents event.Source[*api.OSImage],
	imageEvents event.Source[*api.Image],
	snapshotEvents event.Source[*api.Snapshot],
	opts OSImageReconcilerOptions,
) (*OSImageReconciler, error) {
	if conn == nil {
		return nil, fmt.Errorf("must specify conn")
	}

	if osImageStore == nil {
		return nil, fmt.Errorf("must specify os image store")
	}

	if imageStore == nil {
		return nil, fmt.Errorf("must specify image store")
	}

	if snapshotStore == nil {
		return nil, fmt.Errorf("must specify snapshot store")
	}

	if osImageEvents == nil {
		return nil, fmt.Errorf("must specify os image events")
	}

	if imageEvents == nil {
		return nil, fmt.Errorf("must specify image events")
	}

	if snapshotEvents == nil {
		return nil, fmt.Errorf("must specify snapshot events")
	}

	if opts.Pool == "" {
		return nil, fmt.Errorf("must specify pool")
	}

	if opts.Monitors == "" {
		return nil, fmt.Errorf("must specify monitors")
	}

	if opts.Client == "" {
		return nil, fmt.Errorf("must specify ceph client")
	}

	if opts.PopulatorBufferSize == 0 {
		opts.PopulatorBufferSize = 5 * 1024 * 1024
	}

	if opts.WorkerSize == 0 {
		opts.WorkerSize = 15
	}

	return &OSImageReconciler{
		log:                 log,
		conn:                conn,
		queue:               workqueue.NewTypedRateLimitingQueue[string](workqueue.DefaultTypedControllerRateLimiter[string]()),
		osImageStore:        osImageStore,
		imageStore:          imageStore,
		snapshotStore:       snapshotStore,
		osImageEvents:       osImageEvents,
		imageEvents:         imageEvents,
		snapshotEvents:      snapshotEvents,
		monitors:            opts.Monitors,
		client:              opts.Client,
		pool:                opts.Pool,
		populatorBufferSize: opts.PopulatorBufferSize,
		workerSize:          opts.WorkerSize,
	}, nil
}

type OSImageReconciler struct {
	log  logr.Logger
	conn *rados.Conn

	queue workqueue.TypedRateLimitingInterface[string]

	osImageStore  store.Store[*api.OSImage]
	imageStore    store.Store[*api.Image]
	snapshotStore store.Store[*api.Snapshot]

	osImageEvents  event.Source[*api.OSImage]
	imageEvents    event.Source[*api.Image]
	snapshotEvents event.Source[*api.Snapshot]

	monitors string
	client   string
	pool     string

	populatorBufferSize int64

	workerSize int
}

func (r *OSImageReconciler) Start(ctx context.Context) error {
	log := r.log

	osImgEventReg, err := r.osImageEvents.AddHandler(event.HandlerFunc[*api.OSImage](func(evt event.Event[*api.OSImage]) {
		r.queue.Add(evt.Object.ID)
	}))
	if err != nil {
		return err
	}
	defer func() {
		_ = r.osImageEvents.RemoveHandler(osImgEventReg)
	}()

	imgEventReg, err := r.imageEvents.AddHandler(event.HandlerFunc[*api.Image](func(evt event.Event[*api.Image]) {
		if evt.Type == event.TypeDeleted || (evt.Type == event.TypeUpdated && evt.Object.Status.State != api.ImageStatePending) {
			r.requeueOSImagesForImage(ctx, evt.Object.ID)
		}
	}))
	if err != nil {
		return err
	}
	defer func() {
		_ = r.imageEvents.RemoveHandler(imgEventReg)
	}()

	snapEventReg, err := r.snapshotEvents.AddHandler(event.HandlerFunc[*api.Snapshot](func(evt event.Event[*api.Snapshot]) {
		if evt.Type == event.TypeDeleted || (evt.Type == event.TypeUpdated && evt.Object.Status.State != api.SnapshotStatePending) {
			r.requeueOSImagesForSnapshot(ctx, evt.Object.ID)
		}
	}))
	if err != nil {
		return err
	}
	defer func() {
		_ = r.snapshotEvents.RemoveHandler(snapEventReg)
	}()

	go func() {
		<-ctx.Done()
		r.queue.ShutDown()
	}()

	var wg sync.WaitGroup
	for i := 0; i < r.workerSize; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r.processNextWorkItem(ctx, log) {
			}
		}()
	}

	wg.Wait()
	return nil
}

func (r *OSImageReconciler) requeueOSImagesForImage(ctx context.Context, imageID string) {
	osImages, err := r.osImageStore.List(ctx, store.MatchingFields{api.OSImageBaseImageId: imageID})
	if err != nil {
		r.log.Error(err, "failed to list OS images for base image event requeue")
		return
	}
	for _, osImage := range osImages {
		r.queue.Add(osImage.ID)
	}
}

func (r *OSImageReconciler) requeueOSImagesForSnapshot(ctx context.Context, snapshotID string) {
	osImages, err := r.osImageStore.List(ctx, store.MatchingFields{api.OSImageSnapshotId: snapshotID})
	if err != nil {
		r.log.Error(err, "failed to list OS images for snapshot event requeue")
		return
	}
	for _, osImage := range osImages {
		r.queue.Add(osImage.ID)
	}
}

func (r *OSImageReconciler) processNextWorkItem(ctx context.Context, log logr.Logger) bool {
	id, shutdown := r.queue.Get()
	if shutdown {
		return false
	}
	defer r.queue.Done(id)

	log = log.WithValues("osImageId", id)
	ctx = logr.NewContext(ctx, log)

	if err := r.reconcileOSImage(ctx, id); err != nil {
		log.Error(err, "failed to reconcile OS image")
		r.queue.AddRateLimited(id)
		return true
	}

	r.queue.Forget(id)
	return true
}

const (
	osImageFinalizer = "os-image"
)

func (r *OSImageReconciler) reconcileOSImage(ctx context.Context, id string) error {
	log := logr.FromContextOrDiscard(ctx)

	log.V(1).Info("Get OS image from store")
	osImage, err := r.osImageStore.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to fetch OS image from store: %w", err)
		}
		return nil
	}

	if osImage.DeletedAt != nil {
		if err := r.deleteOSImage(ctx, log, osImage); err != nil {
			return fmt.Errorf("failed to delete OS image: %w", err)
		}
		return nil
	}

	if _, added, err := addFinalizer(ctx, r.osImageStore, osImage, osImageFinalizer); err != nil {
		return fmt.Errorf("failed to set finalizers: %w", err)
	} else if added {
		log.V(1).Info("Added finalizer")
		return nil
	}

	baseImageID := osImage.ID
	snapshotID := osImage.ID

	// Step 1: Get or create base image
	baseImage, err := r.imageStore.Get(ctx, baseImageID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to get base image: %w", err)
		}

		image, err := resolveOSImage(ctx, osImage.Spec.Source.Reference)
		if err != nil {
			return err
		}

		log.V(1).Info("Creating base image", "imageId", baseImageID)
		imageSize := uint64(image.ironcoreImage.RootFS.Descriptor().Size)
		baseImage = &api.Image{
			Metadata: apiutils.Metadata{
				ID: baseImageID,
				Annotations: map[string]string{
					api.OSImageAnnotation: osImage.ID,
				},
			},
			Spec: api.ImageSpec{
				RBDName: ptr.To(rbdBaseImageName),
				Size:    imageSize,
				WWN:     "", // Base image doesn't need WWN
				Limits:  api.Limits{},
				Encryption: api.EncryptionSpec{
					Type: api.EncryptionTypeUnencrypted, // Base images are unencrypted
				},
			},
		}

		baseImage, err = createOrGet(ctx, log, r.imageStore, baseImage, "Base image created", "Base image already exists, fetching")
		if err != nil {
			return fmt.Errorf("failed to create or get base image: %w", err)
		}
	}

	// Step 2: Check base image state
	if baseImage.DeletedAt != nil {
		return fmt.Errorf("base image %s is being deleted", baseImage.ID)
	}
	switch baseImage.Status.State {
	case api.ImageStatePending:
		log.Info("Base image is pending, waiting", "imageId", baseImage.ID)
		return nil
	case api.ImageStateAvailable:
		log.V(1).Info("Base image is available", "imageId", baseImage.ID)
	default:
		return fmt.Errorf("base image %s in unexpected state: %s", baseImage.ID, baseImage.Status.State)
	}

	// Step 3: Get or create snapshot of base image
	snapshot, err := r.snapshotStore.Get(ctx, snapshotID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to get snapshot %s: %w", snapshotID, err)
		}

		image, err := resolveOSImage(ctx, osImage.Spec.Source.Reference)
		if err != nil {
			return err
		}

		// Step 3.5: Populate base image before taking snapshot
		if err := r.populateBaseImage(ctx, log, baseImage, image.ironcoreImage); err != nil {
			return fmt.Errorf("failed to populate RBD base image: %w", err)
		}

		// Create snapshot
		log.V(1).Info("Creating snapshot of RBD base image", "snapshotId", snapshotID, "imageId", baseImageID)
		snapshot = &api.Snapshot{
			Metadata: apiutils.Metadata{
				ID: snapshotID,
				Annotations: map[string]string{
					api.OSImageAnnotation: osImage.ID,
				},
			},
			Spec: api.SnapshotSpec{
				RBDName:    ptr.To(ImageSnapshotVersion),
				ImageRef:   baseImageID,
				Protection: api.SnapshotProtectionProtected, // Protection needed for cloning
			},
		}

		snapshot, err = createOrGet(ctx, log, r.snapshotStore, snapshot, "Snapshot created", "Snapshot already exists, fetching")
		if err != nil {
			return fmt.Errorf("failed to create or get snapshot: %w", err)
		}
	}

	// Step 4: Check snapshot state
	if snapshot.DeletedAt != nil {
		return fmt.Errorf("snapshot %s is being deleted", snapshot.ID)
	}
	switch snapshot.Status.State {
	case api.SnapshotStatePending:
		log.Info("Snapshot is pending, waiting", "snapshotId", snapshot.ID)
		return nil
	case api.SnapshotStateReady:
		log.V(1).Info("Snapshot is ready", "snapshotId", snapshot.ID)
	case api.SnapshotStateFailed:
		log.Info("Snapshot failed, recreating", "snapshotId", snapshot.ID)
		if err := r.snapshotStore.Delete(ctx, snapshot.ID); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("failed to delete snapshot %s: %w", snapshot.ID, err)
			}
		}
		log.V(1).Info("Deleted failed snapshot", "snapshotId", snapshot.ID)
		return nil
	default:
		return fmt.Errorf("snapshot %s in unexpected state: %s", snapshotID, snapshot.Status.State)
	}

	// Step 5: Update OS image state
	var snapshotRef string
	if osImage.Status.SnapshotRef != nil {
		snapshotRef = *osImage.Status.SnapshotRef
	} else {
		snapshotRef = ""
	}
	needsUpdate := osImage.Status.State != api.OSImageStateAvailable ||
		osImage.Status.Size != snapshot.Status.Size ||
		snapshotRef != snapshot.ID

	if !needsUpdate {
		log.V(1).Info("OS image is up to date, nothing to do")
		return nil
	}

	osImage.Status.State = api.OSImageStateAvailable
	osImage.Status.Size = snapshot.Status.Size
	osImage.Status.SnapshotRef = &snapshot.ID

	if _, err = r.osImageStore.Update(ctx, osImage); err != nil {
		return fmt.Errorf("failed to update OS image metadata: %w", err)
	}
	return nil
}

func (r *OSImageReconciler) deleteOSImage(ctx context.Context, log logr.Logger, osImage *api.OSImage) error {
	if !slices.Contains(osImage.Finalizers, osImageFinalizer) {
		log.V(1).Info("OS image has no finalizer: done")
		return nil
	}

	// The base image and the snapshot of an OS image share the OS image ID, so
	// deletion does not need to resolve the image reference in the registry.
	baseImageID := osImage.ID
	snapshotID := osImage.ID

	if err := r.snapshotStore.Delete(ctx, snapshotID); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to delete snapshot %s: %w", snapshotID, err)
		}
		log.V(1).Info("Snapshot already deleted", "snapshotId", snapshotID)
	} else {
		log.Info("Snapshot deleted", "snapshotId", snapshotID)
	}

	if err := r.imageStore.Delete(ctx, baseImageID); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to delete base image %s: %w", baseImageID, err)
		}
		log.V(1).Info("Base image already deleted", "imageId", baseImageID)
	} else {
		log.Info("Base image deleted", "imageId", baseImageID)
	}

	if _, removed, err := removeFinalizer(ctx, r.osImageStore, osImage, osImageFinalizer); store.IgnoreErrNotFound(err) != nil {
		return fmt.Errorf("failed to update OS image metadata: %w", err)
	} else if removed {
		log.V(1).Info("Removed finalizer")
	}
	return nil
}

type resolvedOSImage struct {
	ironcoreImage *ironcoreimage.Image
	// digest is the manifest digest of the OCI image, e.g. "sha256:...".
	digest string
}

func resolveOSImage(ctx context.Context, imageRef string) (*resolvedOSImage, error) {
	// createImageSource does not need a platform, as OSImages are not multi-arch.
	// The OCI reference of OSImages is already resolved to a specific architecture.
	// (Different architectures of the same OS must be backed by different base images,
	// and therefore need different OSImage resources.)
	imageSource, err := createImageSource(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create image source: %w", err)
	}
	ociImage, err := imageSource.Resolve(ctx, imageRef)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve OCI image %s: %w", imageRef, err)
	}
	ironcoreImage, err := ironcoreimage.ResolveImage(ctx, ociImage)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve IronCore image: %w", err)
	}
	if ironcoreImage.RootFS == nil {
		return nil, fmt.Errorf("IronCore image %s has no rootfs", imageRef)
	}
	return &resolvedOSImage{
		ironcoreImage: ironcoreImage,
		digest:        ociImage.Descriptor().Digest.String(),
	}, nil
}

// TODO: long running operation; move to background worker?
func (r *OSImageReconciler) populateBaseImage(ctx context.Context, log logr.Logger, baseImage *api.Image, ironcoreImage *ironcoreimage.Image) error {
	ioCtx, err := r.conn.OpenIOContext(r.pool)
	if err != nil {
		return fmt.Errorf("unable to get RADOS IOContext: %w", err)
	}
	defer ioCtx.Destroy()

	rbdImage, err := librbd.OpenImage(ioCtx, api.RBDImageName(baseImage), librbd.NoSnapshot)
	if err != nil {
		if !errors.Is(err, librbd.ErrNotFound) {
			return fmt.Errorf("failed to open RBD base image: %w", err)
		}
		return fmt.Errorf("RBD base image not found: %w", err)
	}
	defer closeImage(log, rbdImage)

	// TODO: How to make sure population only happens once? state update?
	// TODO: how to make sure only one reconciler attempts population at a time?
	if err := copyRootFSToImage(ctx, log, ironcoreImage.RootFS, rbdImage, r.populatorBufferSize); err != nil {
		return fmt.Errorf("failed to populate RBD base image: %w", err)
	}

	return nil
}

func copyRootFSToImage(ctx context.Context, log logr.Logger, rootFS image.Layer, rbdImage *librbd.Image, bufferSize int64) error {
	content, err := rootFS.Content(ctx)
	if err != nil {
		return fmt.Errorf("could not get rootfs content: %w", err)
	}
	defer func() {
		if closeErr := content.Close(); closeErr != nil {
			log.Error(closeErr, "failed to close rootfs content reader")
		}
	}()
	size := rootFS.Descriptor().Size

	throughputReader := rater.NewRater(content)
	var written atomic.Int64
	log.Info("Populating RBD base image", "imageId", rbdImage.GetName(), "size", fmt.Sprintf("%d b", size), "written", fmt.Sprintf("%d b", written.Load()))

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	done := make(chan struct{})

	go func() {
		for {
			select {
			case <-ticker.C:
				log.V(1).Info("Populating RBD base image", "imageId", rbdImage.GetName(), "rate", throughputReader.String(), "size", fmt.Sprintf("%d b", size), "written", fmt.Sprintf("%d b", written.Load()))
			case <-done:
				return
			}
		}
	}()
	defer func() { close(done) }()

	buffer := make([]byte, bufferSize)
	countWriter := &countingWriter{writer: rbdImage, written: &written}
	if _, err := io.CopyBuffer(countWriter, throughputReader, buffer); err != nil {
		return fmt.Errorf("failed to copy image contents onto RBD image: %w", err)
	}

	log.Info("Finished populating RBD base image", "imageId", rbdImage.GetName(), "size", fmt.Sprintf("%d b", size), "written", fmt.Sprintf("%d b", written.Load()))
	return nil
}

type countingWriter struct {
	writer  io.Writer
	written *atomic.Int64
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.writer.Write(p)
	cw.written.Add(int64(n))
	return n, err
}
