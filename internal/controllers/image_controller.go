// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ceph/go-ceph/rados"
	librbd "github.com/ceph/go-ceph/rbd"
	"github.com/go-logr/logr"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/encryption"
	"github.com/ironcore-dev/ceph-provider/internal/round"
	"github.com/ironcore-dev/provider-utils/eventutils/event"
	"github.com/ironcore-dev/provider-utils/eventutils/recorder"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/workqueue"
)

const (
	LimitMetadataPrefix = "conf_"
	WWNKey              = "wwn"
)

type ImageReconcilerOptions struct {
	Monitors   string
	Client     string
	Pool       string
	WorkerSize int
}

func NewImageReconciler(
	log logr.Logger,
	conn *rados.Conn,
	imageStore store.Store[*api.Image],
	snapshotStore store.Store[*api.Snapshot],
	imageEvents event.Source[*api.Image],
	snapshotEvents event.Source[*api.Snapshot],
	keyEncryption encryption.Encryptor,
	eventRecorder recorder.EventRecorder,
	opts ImageReconcilerOptions,
) (*ImageReconciler, error) {
	if conn == nil {
		return nil, fmt.Errorf("must specify conn")
	}

	if imageStore == nil {
		return nil, fmt.Errorf("must specify image store")
	}

	if snapshotStore == nil {
		return nil, fmt.Errorf("must specify snapshot store")
	}

	if imageEvents == nil {
		return nil, fmt.Errorf("must specify image events")
	}

	if snapshotEvents == nil {
		return nil, fmt.Errorf("must specify snapshot events")
	}

	if keyEncryption == nil {
		return nil, fmt.Errorf("must specify key encryption")
	}

	if eventRecorder == nil {
		return nil, fmt.Errorf("must specify event recorder")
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

	if opts.WorkerSize == 0 {
		opts.WorkerSize = 15
	}

	return &ImageReconciler{
		log:                 log,
		conn:                conn,
		queue:               workqueue.NewTypedRateLimitingQueue[string](workqueue.DefaultTypedControllerRateLimiter[string]()),
		imageStore:          imageStore,
		snapshotStore:       snapshotStore,
		eventRecorder:       eventRecorder,
		imageEvents:         imageEvents,
		snapshotEvents:      snapshotEvents,
		monitors:            opts.Monitors,
		client:              opts.Client,
		pool:                opts.Pool,
		keyEncryption:       keyEncryption,

		workerSize:     opts.WorkerSize,
	}, nil
}

type ImageReconciler struct {
	log  logr.Logger
	conn *rados.Conn

	queue workqueue.TypedRateLimitingInterface[string]

	imageStore    store.Store[*api.Image]
	snapshotStore store.Store[*api.Snapshot]
	// eventRecorder records events about images. The volume server reports
	// them over IRI as events of the volumes the images back.
	eventRecorder recorder.EventRecorder

	imageEvents    event.Source[*api.Image]
	snapshotEvents event.Source[*api.Snapshot]

	monitors string
	client   string
	pool     string

	keyEncryption encryption.Encryptor

	workerSize int
}

func (r *ImageReconciler) Start(ctx context.Context) error {
	log := r.log

	imgEventReg, err := r.imageEvents.AddHandler(event.HandlerFunc[*api.Image](func(evt event.Event[*api.Image]) {
		r.queue.Add(evt.Object.ID)
	}))
	if err != nil {
		return err
	}
	defer func() {
		_ = r.imageEvents.RemoveHandler(imgEventReg)
	}()

	snapEventReg, err := r.snapshotEvents.AddHandler(event.HandlerFunc[*api.Snapshot](func(evt event.Event[*api.Snapshot]) {
		if evt.Type == event.TypeDeleted || (evt.Type == event.TypeUpdated && evt.Object.Status.State != api.SnapshotStatePending) {
			r.requeueImagesForSnapshot(ctx, evt.Object.ID)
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

func (r *ImageReconciler) requeueImagesForSnapshot(ctx context.Context, snapshotID string) {
	images, err := r.imageStore.List(ctx, store.MatchingFields{api.ImageSpecSnapshotSourceField: snapshotID})
	if err != nil {
		r.log.Error(err, "failed to list images for snapshot event requeue")
		return
	}
	for _, img := range images {
		r.queue.Add(img.ID)
	}
}

func (r *ImageReconciler) processNextWorkItem(ctx context.Context, log logr.Logger) bool {
	id, shutdown := r.queue.Get()
	if shutdown {
		return false
	}
	defer r.queue.Done(id)

	log = log.WithValues("imageId", id)
	ctx = logr.NewContext(ctx, log)

	if err := r.reconcileImage(ctx, id); err != nil {
		log.Error(err, "failed to reconcile image")
		r.queue.AddRateLimited(id)
		return true
	}

	r.queue.Forget(id)
	return true
}

const (
	imageFinalizer = "image"
)

func (r *ImageReconciler) reconcileImage(ctx context.Context, id string) error {
	log := logr.FromContextOrDiscard(ctx)

	log.V(1).Info("Get image from store")
	image, err := r.imageStore.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to fetch image from store: %w", err)
		}
		return nil
	}

	if image.DeletedAt != nil {
		if err := r.deleteImage(ctx, log, image); err != nil {
			return fmt.Errorf("failed to delete image: %w", err)
		}
		return nil
	}

	if _, added, err := addFinalizer(ctx, r.imageStore, image, imageFinalizer); err != nil {
		return fmt.Errorf("failed to set finalizers: %w", err)
	} else if added {
		log.V(1).Info("Added finalizer")
		return nil
	}

	ioCtx, err := r.conn.OpenIOContext(r.pool)
	if err != nil {
		return fmt.Errorf("unable to get RADOS IOContext: %w", err)
	}
	defer ioCtx.Destroy()

	rbdImageName := api.RBDImageName(image)
	rbdImage, err := librbd.OpenImage(ioCtx, rbdImageName, librbd.NoSnapshot)
	if err != nil {
		if !errors.Is(err, librbd.ErrNotFound) {
			return fmt.Errorf("failed to open RBD image: %w", err)
		}
		log.V(1).Info("RBD image not found, creating")
		if ok, err := r.createImage(ctx, ioCtx, log, image); err != nil {
			return fmt.Errorf("failed to create RBD image: %w", err)
		} else if !ok {
			// Image creation is not yet complete
			return nil
		}
		rbdImage, err = librbd.OpenImage(ioCtx, rbdImageName, librbd.NoSnapshot)
		if err != nil {
			return fmt.Errorf("failed to open RBD image after creation: %w", err)
		}
	}
	defer closeImage(log, rbdImage)

	if image.Spec.SnapshotSource != nil {
		snapshotID := *image.Spec.SnapshotSource
		snapshot, err := r.snapshotStore.Get(ctx, snapshotID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("failed to get source snapshot from store: %w", err)
		}
		// Flatten images if their snapshot source is deleted
		if snapshot == nil || snapshot.DeletedAt != nil {
			if _, err := rbdImage.GetParent(); err != nil {
				if !errors.Is(err, librbd.ErrNotFound) {
					return fmt.Errorf("failed to get RBD parent snapshot: %w", err)
				}
				log.V(1).Info("RBD image is flattened", "snapshotId", snapshotID)
			} else {
				log.Info("Flattening RBD image", "snapshotId", snapshotID)
				// TODO: Run flatten asynchronously
				// TODO: Ensure only a single flatten operation is running at a time
				if err := rbdImage.Flatten(); err != nil {
					return fmt.Errorf("failed to flatten RBD image: %w", err)
				}
				log.Info("RBD image successfully flattened", "snapshotId", snapshotID)
			}

			// Remove finalizer from source snapshot to signal the image has been flattened,
			// so the image is no longer connected to the snapshot
			if snapshot != nil {
				sourceSnapshotFinalizer := fmt.Sprintf("%s/%s", imageFinalizer, image.ID)
				if _, removed, err := removeFinalizer(ctx, r.snapshotStore, snapshot, sourceSnapshotFinalizer); err != nil {
					return fmt.Errorf("failed to remove finalizer from source snapshot: %w", err)
				} else if removed {
					log.V(1).Info("Removed finalizer from source snapshot", "snapshotId", snapshot.ID)
				}
			}
		}
	} else {
		if parent, err := rbdImage.GetParent(); err != nil {
			if !errors.Is(err, librbd.ErrNotFound) {
				return fmt.Errorf("failed to get RBD image parent info: %w", err)
			}
		} else {
			log.Info("Image has no snapshot source configured, but has a parent in Ceph. Flattening RBD image", "snapshotId", parent.Snap.SnapName)
			// TODO: Run flatten asynchronously
			// TODO: Ensure only a single flatten operation is running at a time
			if err := rbdImage.Flatten(); err != nil {
				return fmt.Errorf("failed to flatten image: %w", err)
			}
			log.Info("RBD image successfully flattened", "snapshotId", parent.Snap.SnapName)
		}
	}

	if image.Status.Encryption != api.EncryptionStateHeaderSet && image.Spec.Encryption.Type == api.EncryptionTypeEncrypted {
		passphrase, err := r.keyEncryption.Decrypt(image.Spec.Encryption.EncryptedPassphrase)
		if err != nil {
			return fmt.Errorf("failed to decrypt passphrase: %w", err)
		}

		if err := rbdImage.EncryptionFormat(librbd.EncryptionOptionsLUKS2{
			Alg:        librbd.EncryptionAlgorithmAES256,
			Passphrase: passphrase,
		}); err != nil {
			r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "ConfigureEncryptionFailed", "ConfigureEncryption", "Failed to configure encryption header: %s", err)
			return fmt.Errorf("failed to set encryption format: %w", err)
		}
		image.Status.Encryption = api.EncryptionStateHeaderSet
		if _, err = r.imageStore.Update(ctx, image); err != nil {
			return fmt.Errorf("failed to update image metadata: %w", err)
		}
		r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeNormal, "ConfigureEncryptionSucceeded", "ConfigureEncryption", "Encryption header configured")
		return nil
	}

	newSize := round.OffBytes(image.Spec.Size)
	currentSize, err := rbdImage.GetSize()
	if err != nil {
		return fmt.Errorf("failed to get current RBD image size: %w", err)
	}
	if currentSize != newSize {
		log.Info("Resizing RBD image", "currentSize", currentSize, "newSize", newSize)
		if err := rbdImage.Resize(newSize); err != nil {
			r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "UpdateImageSizeFailed", "ResizeImage", "Failed to resize image: %s", err)
			return fmt.Errorf("failed to resize RBD image: %w", err)
		}
		image.Status.Size = newSize
		if _, err := r.imageStore.Update(ctx, image); err != nil {
			return fmt.Errorf("failed to update image status after resize: %w", err)
		}
		r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeNormal, "UpdatedImageSizeSucceeded", "ResizeImage", "Updated image size. requestedSize: %d currentSize: %d", newSize, currentSize)
		return nil
	}

	metadata, err := rbdImage.ListMetadata()
	if err != nil {
		return fmt.Errorf("failed to list image metadata: %w", err)
	}

	if wwn, ok := metadata[WWNKey]; !ok || wwn != image.Spec.WWN {
		if err := rbdImage.SetMetadata(WWNKey, image.Spec.WWN); err != nil {
			return fmt.Errorf("failed to set wwn (%s): %w", image.Spec.WWN, err)
		}
	}

	var setLimits []string
	for limit, value := range image.Spec.Limits {
		metaKey := fmt.Sprintf("%s%s", LimitMetadataPrefix, limit)
		metaVal := strconv.FormatInt(value, 10)

		if actualVal, ok := metadata[metaKey]; !ok || actualVal != metaVal {
			if err := rbdImage.SetMetadata(metaKey, metaVal); err != nil {
				r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "SetImageLimitFailed", "SetImageLimits", "Failed to set image limit: %s", err)
				return fmt.Errorf("failed to set limit (%s): %w", metaKey, err)
			}
			setLimits = append(setLimits, fmt.Sprintf("%s=%s", limit, metaVal))
		}
	}
	if len(setLimits) > 0 {
		// Record one event for all limits written in this reconcile instead of one
		// per limit, so a new volume doesn't flood the bounded event store.
		slices.Sort(setLimits)
		r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeNormal, "SetImageLimitSucceeded", "SetImageLimits", "Image limits set: %s", strings.Join(setLimits, ", "))
	}

	// TODO: Think about caching the ceph auth key instead of re-fetching it on every reconcile loop.
	user, key, err := fetchAuth(r.client, r.conn)
	if err != nil {
		return fmt.Errorf("failed to fetch credentials: %w", err)
	}

	newAccess := &api.ImageAccess{
		Monitors: r.monitors,
		Handle:   fmt.Sprintf("%s/%s", r.pool, rbdImageName),
		User:     user,
		UserKey:  key,
	}

	needsUpdate := image.Status.State != api.ImageStateAvailable ||
		image.Status.Size != newSize ||
		!equalAccess(image.Status.Access, newAccess)

	if !needsUpdate {
		log.V(1).Info("Image is up to date, nothing to do")
		return nil
	}

	image.Status.State = api.ImageStateAvailable
	image.Status.Access = newAccess
	image.Status.Size = newSize

	if _, err = r.imageStore.Update(ctx, image); err != nil {
		return fmt.Errorf("failed to update image metadata: %w", err)
	}
	return nil
}

func (r *ImageReconciler) createImage(ctx context.Context, ioCtx *rados.IOContext, log logr.Logger, image *api.Image) (bool, error) {
	options := librbd.NewRbdImageOptions()
	defer options.Destroy()
	if err := options.SetString(librbd.ImageOptionDataPool, r.pool); err != nil {
		return false, fmt.Errorf("failed to set data pool: %w", err)
	}

	// Create empty image if no snapshot source is given
	rbdImageName := api.RBDImageName(image)
	if image.Spec.SnapshotSource == nil {
		if err := librbd.CreateImage(ioCtx, rbdImageName, round.OffBytes(image.Spec.Size), options); err != nil {
			if !errors.Is(err, librbd.ErrExist) {
				r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "EmptyImageCreationFailed", "CreateImage", "Empty image creation failed: %s", err)
				return false, fmt.Errorf("failed to create RBD image: %w", err)
			}
			log.V(1).Info("RBD image already exists")
		} else {
			log.Info("Created RBD image")
			r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeNormal, "EmptyImageCreationSucceeded", "CreateImage", "Created empty image. bytes: %d", image.Spec.Size)
		}
		return true, nil
	}

	snapshotRef := *image.Spec.SnapshotSource
	snapshot, err := r.snapshotStore.Get(ctx, snapshotRef)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, fmt.Errorf("source snapshot '%s' not found: %w", snapshotRef, err)
		}
		return false, fmt.Errorf("failed to get source snapshot: %w", err)
	}

	// If the source snapshot is being deleted, clean up the finalizer and error out.
	if snapshot.DeletedAt != nil {
		sourceSnapshotFinalizer := fmt.Sprintf("%s/%s", imageFinalizer, image.ID)
		if _, removed, err := removeFinalizer(ctx, r.snapshotStore, snapshot, sourceSnapshotFinalizer); err != nil {
			return false, fmt.Errorf("failed to remove finalizer from deleting source snapshot: %w", err)
		} else if removed {
			log.V(1).Info("Removed finalizer from deleting source snapshot, no clone exists", "snapshotId", snapshot.ID)
		}
		return false, fmt.Errorf("source snapshot '%s' is being deleted", snapshotRef)
	}

	if snapshot.Status.Size > image.Spec.Size {
		r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "ImageSizeIsSmallerThanSnapshotSize", "CreateImageFromSnapshot", "image %s size is smaller than snapshot size: %d < %d", image.ID, image.Spec.Size, snapshot.Status.Size)
		return false, fmt.Errorf("image size is smaller than source snapshot size: (%d < %d)", image.Spec.Size, snapshot.Status.Size)
	}

	switch snapshot.Status.State {
	case api.SnapshotStatePending:
		log.Info("Source snapshot is pending, waiting", "snapshotId", snapshot.ID)
		return false, nil
	case api.SnapshotStateReady:
		log.V(1).Info("Source snapshot is ready", "snapshotId", snapshot.ID)
	case api.SnapshotStateFailed:
		return false, fmt.Errorf("source snapshot %s is failed", snapshotRef)
	default:
		return false, fmt.Errorf("source snapshot %s is in unknown state '%s'", snapshotRef, snapshot.Status.State)
	}

	parentImage, err := r.imageStore.Get(ctx, snapshot.Spec.ImageRef)
	if err != nil {
		return false, fmt.Errorf("failed to get parent image of source snapshot %s: %w", snapshot.ID, err)
	}

	// Put finalizer on source snapshot to allow the image to be flattened before snapshot deletion
	sourceSnapshotFinalizer := fmt.Sprintf("%s/%s", imageFinalizer, image.ID)
	var added bool
	if snapshot, added, err = addFinalizer(ctx, r.snapshotStore, snapshot, sourceSnapshotFinalizer); err != nil {
		return false, fmt.Errorf("failed to set finalizers on source snapshot: %w", err)
	} else if added {
		log.V(1).Info("Added finalizer to source snapshot", "snapshotId", snapshot.ID)
	}

	rbdParentImageName := api.RBDImageName(parentImage)
	rbdSnapshotName := api.RBDSnapshotName(snapshot)
	if err := librbd.CloneImage(ioCtx, rbdParentImageName, rbdSnapshotName, ioCtx, rbdImageName, options); err != nil {
		if !errors.Is(err, librbd.ErrExist) {
			r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeWarning, "CreateImageFromSnapshotFailed", "CreateImageFromSnapshot", "Failed to clone rbd image: %s", err)
			return false, fmt.Errorf("failed to clone RBD image: %w", err)
		}
		log.V(1).Info("RBD clone already exists", "snapshotId", snapshot.ID)
	} else {
		log.Info("Cloned RBD image from snapshot", "snapshotId", snapshot.ID)
		r.eventRecorder.Eventf(image.Metadata, corev1.EventTypeNormal, "CreateImageFromSnapshotSucceeded", "CreateImageFromSnapshot", "Created image from snapshot. bytes: %d", image.Spec.Size)
	}

	return true, nil
}

func (r *ImageReconciler) deleteImage(ctx context.Context, log logr.Logger, image *api.Image) error {
	if !slices.Contains(image.Finalizers, imageFinalizer) {
		log.V(1).Info("Image has no finalizer: done")
		return nil
	}

	if len(image.Finalizers) > 1 {
		log.V(1).Info("Image has too many finalizers: waiting")
		return nil
	}

	ioCtx, err := r.conn.OpenIOContext(r.pool)
	if err != nil {
		return fmt.Errorf("unable to get RADOS IOContext: %w", err)
	}
	defer ioCtx.Destroy()

	rbdImageName := api.RBDImageName(image)
	if err := librbd.RemoveImage(ioCtx, rbdImageName); err != nil && !errors.Is(err, librbd.ErrNotFound) {
		return fmt.Errorf("failed to remove RBD image %s: %w", rbdImageName, err)
	}
	log.Info("RBD image removed")

	// Remove finalizer from source snapshot. The RBD child image has been deleted,
	// so it should not block snapshot deletion anymore
	if image.Spec.SnapshotSource != nil {
		snapshot, err := r.snapshotStore.Get(ctx, *image.Spec.SnapshotSource)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("failed to get source snapshot from store: %w", err)
			}
			log.V(1).Info("Source snapshot already deleted", "snapshotId", *image.Spec.SnapshotSource)
		} else {
			sourceSnapshotFinalizer := fmt.Sprintf("%s/%s", imageFinalizer, image.ID)
			if _, removed, err := removeFinalizer(ctx, r.snapshotStore, snapshot, sourceSnapshotFinalizer); err != nil {
				return fmt.Errorf("failed to remove finalizer from source snapshot: %w", err)
			} else if removed {
				log.V(1).Info("Removed finalizer from source snapshot", "snapshotId", snapshot.ID)
			}
		}
	}

	if _, removed, err := removeFinalizer(ctx, r.imageStore, image, imageFinalizer); store.IgnoreErrNotFound(err) != nil {
		return fmt.Errorf("failed to update image metadata: %w", err)
	} else if removed {
		log.V(1).Info("Removed finalizer")
	}
	return nil
}

type fetchAuthResponse struct {
	Key string `json:"key"`
}

func fetchAuth(client string, conn *rados.Conn) (string, string, error) {
	cmd, err := json.Marshal(map[string]string{
		"prefix": "auth get-key",
		"entity": client,
		"format": "json",
	})
	if err != nil {
		return "", "", fmt.Errorf("unable to marshal mon command: %w", err)
	}

	data, _, err := conn.MonCommand(cmd)
	if err != nil {
		return "", "", fmt.Errorf("failed to execute mon command: %w", err)
	}

	response := fetchAuthResponse{}
	if err := json.Unmarshal(data, &response); err != nil {
		return "", "", fmt.Errorf("unable to unmarshal mon response: %w", err)
	}

	return strings.TrimPrefix(client, "client."), response.Key, nil
}

func equalAccess(a, b *api.ImageAccess) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Monitors == b.Monitors &&
		a.Handle == b.Handle &&
		a.User == b.User &&
		a.UserKey == b.UserKey
}
