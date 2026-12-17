// SPDX-FileCopyrightText: Contributors to the IronCore project
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	goflag "flag"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/ironcore-dev/brokers/common"
	"github.com/ironcore-dev/ceph-provider/api"
	"github.com/ironcore-dev/ceph-provider/internal/ceph"
	"github.com/ironcore-dev/ceph-provider/internal/controllers"
	"github.com/ironcore-dev/ceph-provider/internal/encryption"
	"github.com/ironcore-dev/ceph-provider/internal/migration"
	"github.com/ironcore-dev/ceph-provider/internal/migration/legacy"
	"github.com/ironcore-dev/ceph-provider/internal/omap"
	"github.com/ironcore-dev/ceph-provider/internal/strategy"
	"github.com/ironcore-dev/ceph-provider/internal/vcr"
	"github.com/ironcore-dev/ceph-provider/internal/volumeserver"
	"github.com/ironcore-dev/ironcore-image/oci/remote"
	iriv1alpha1 "github.com/ironcore-dev/ironcore/iri/apis/volume/v1alpha1"
	"github.com/ironcore-dev/provider-utils/eventutils/event"
	eventrecorder "github.com/ironcore-dev/provider-utils/eventutils/recorder"
	"github.com/ironcore-dev/provider-utils/storeutils/store"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type Options struct {
	Address string

	PathSupportedVolumeClasses string

	Ceph CephOptions
}

type CephOptions struct {
	Monitors    string
	User        string
	KeyFile     string
	KeyringFile string
	Pool        string
	Client      string

	ConnectTimeout time.Duration

	BurstFactor            int64
	BurstDurationInSeconds int64

	PopulatorBufferSize int64

	KeyEncryptionKeyPath string

	VolumeEventStoreOptions eventrecorder.EventStoreOptions

	WorkerSize       int
	OmapIteratorSize int64
}

func (o *Options) Defaults() {
	o.Ceph.ConnectTimeout = 10 * time.Second
	o.Ceph.BurstFactor = 10
	o.Ceph.BurstDurationInSeconds = 15
	o.Ceph.PopulatorBufferSize = 5 * 1024 * 1024
	o.Ceph.WorkerSize = 15
	o.Ceph.OmapIteratorSize = 1000
}

func (o *Options) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.Address, "address", "/var/run/iri-volumeprovider.sock", "Address to listen on.")

	fs.StringVar(&o.PathSupportedVolumeClasses, "supported-volume-classes", o.PathSupportedVolumeClasses, "File containing supported volume classes.")

	fs.Int64Var(&o.Ceph.BurstFactor, "limits-burst-factor", o.Ceph.BurstFactor, "Defines the factor to calculate the burst limits.")
	fs.Int64Var(&o.Ceph.BurstDurationInSeconds, "limits-burst-duration", o.Ceph.BurstDurationInSeconds, "Defines the burst duration in seconds.")

	fs.Int64Var(&o.Ceph.PopulatorBufferSize, "populator-buffer-size", o.Ceph.PopulatorBufferSize, "Defines the buffer size (in bytes) which is used for downloading a image.")

	fs.StringVar(&o.Ceph.Monitors, "ceph-monitors", o.Ceph.Monitors, "Ceph Monitors to connect to.")
	fs.DurationVar(&o.Ceph.ConnectTimeout, "ceph-connect-timeout", o.Ceph.ConnectTimeout, "Connect timeout for establishing a connection to ceph.")
	fs.StringVar(&o.Ceph.User, "ceph-user", o.Ceph.User, "Ceph User.")
	fs.StringVar(&o.Ceph.KeyFile, "ceph-key-file", o.Ceph.KeyFile, "ceph-key-file or ceph-keyring-file must be provided (ceph-key-file has precedence). ceph-key-file contains contains only the ceph key.")
	fs.StringVar(&o.Ceph.KeyringFile, "ceph-keyring-file", o.Ceph.KeyringFile, "ceph-key-file or ceph-keyring-file must be provided (ceph-key-file has precedence)s. ceph-keyring-file contains the ceph key and client information.")
	fs.StringVar(&o.Ceph.Pool, "ceph-pool", o.Ceph.Pool, "Ceph pool which is used to store objects.")
	fs.StringVar(&o.Ceph.Client, "ceph-client", o.Ceph.Client, "Ceph client which grants access to pools/images eg. 'client.volumes'")
	fs.StringVar(&o.Ceph.KeyEncryptionKeyPath, "ceph-kek-path", o.Ceph.KeyEncryptionKeyPath, "path to the key encryption key file (32 Bit - KEK) to encrypt volume keys.")
	fs.IntVar(&o.Ceph.VolumeEventStoreOptions.MaxEvents, "volume-event-max-events", 100, "Maximum number of volume events that can be stored.")
	fs.DurationVar(&o.Ceph.VolumeEventStoreOptions.TTL, "volume-event-ttl", 5*time.Minute, "Time to live for volume events.")
	fs.DurationVar(&o.Ceph.VolumeEventStoreOptions.ResyncInterval, "volume-event-resync-interval", 1*time.Minute, "Interval for resynchronizing the volume events.")

	fs.IntVar(&o.Ceph.WorkerSize, "worker-size", o.Ceph.WorkerSize, "Defines the factor to calculate the burst limits.")
	fs.Int64Var(&o.Ceph.OmapIteratorSize, "omap-iterator-size", o.Ceph.OmapIteratorSize, "Batch size used when iterating omap values during List.")
}

func (o *Options) MarkFlagsRequired(cmd *cobra.Command) {
	_ = cmd.MarkFlagRequired("available-volume-classes")
	_ = cmd.MarkFlagRequired("ceph-monitors")
	_ = cmd.MarkFlagRequired("ceph-pool")
	_ = cmd.MarkFlagRequired("ceph-kek-path")
}

func Command() *cobra.Command {
	var (
		zapOpts = zap.Options{Development: true}
		opts    Options
	)

	cmd := &cobra.Command{
		Use: "volume",
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			logger := zap.New(zap.UseFlagOptions(&zapOpts))
			ctrl.SetLogger(logger)
			cmd.SetContext(ctrl.LoggerInto(cmd.Context(), ctrl.Log))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return Run(cmd.Context(), opts)
		},
	}

	goFlags := goflag.NewFlagSet("", 0)
	zapOpts.BindFlags(goFlags)
	cmd.PersistentFlags().AddGoFlagSet(goFlags)

	opts.Defaults()
	opts.AddFlags(cmd.Flags())
	opts.MarkFlagsRequired(cmd)

	return cmd
}

func configureCephAuth(opts *CephOptions) (func() error, error) {
	noOpCleanup := func() error { return nil }
	if opts.KeyFile == "" && opts.KeyringFile == "" {
		return noOpCleanup, fmt.Errorf("ceph-key-file or ceph-keyring-file needs to be defined")
	}

	if opts.KeyFile != "" {
		return noOpCleanup, nil
	}

	key, err := ceph.GetKeyFromKeyring(opts.KeyringFile)
	if err != nil {
		return noOpCleanup, fmt.Errorf("failed to get key from keyring: %w", err)
	}

	file, err := os.CreateTemp("", "key")
	if err != nil {
		return noOpCleanup, fmt.Errorf("failed to create temp file: %w", err)
	}
	cleanup := func() error {
		return os.Remove(file.Name())
	}

	_, err = file.WriteString(key)
	if err != nil {
		return cleanup, fmt.Errorf("failed to write key to temp file: %w", err)
	}

	opts.KeyFile = file.Name()

	return cleanup, nil
}

func Run(ctx context.Context, opts Options) error {
	log := ctrl.LoggerFrom(ctx)
	setupLog := log.WithName("setup")

	if opts.Ceph.WorkerSize <= 1 {
		err := fmt.Errorf("invalid configuration: worker-size must be greater than 1, but got %d", opts.Ceph.WorkerSize)
		setupLog.Error(err, "Worker size validation failed")
		return err
	}

	cleanup, err := configureCephAuth(&opts.Ceph)
	if err != nil {
		return fmt.Errorf("failed to configure ceph auth: %w", err)
	}
	defer func() {
		err := cleanup()
		if err != nil {
			setupLog.Error(err, "failed to cleanup")
		}
	}()

	setupLog.Info("Initializing key encryptor")
	encryptor, err := encryption.NewAesGcmEncryptor(opts.Ceph.KeyEncryptionKeyPath)
	if err != nil {
		return fmt.Errorf("failed to init encryptor: %w", err)
	}

	setupLog.Info("Establishing ceph connection", "Monitors", opts.Ceph.Monitors, "User", opts.Ceph.User, "Timeout", opts.Ceph.ConnectTimeout)
	connectCtx, cancelConnect := context.WithTimeout(ctx, opts.Ceph.ConnectTimeout)
	defer cancelConnect()
	conn, err := ceph.ConnectToRados(connectCtx, ceph.Credentials{
		Monitors: opts.Ceph.Monitors,
		User:     opts.Ceph.User,
		Keyfile:  opts.Ceph.KeyFile,
	})
	if err != nil {
		return fmt.Errorf("failed to establish rados connection: %w", err)
	}

	if err := ceph.CheckIfPoolExists(conn, opts.Ceph.Pool); err != nil {
		return fmt.Errorf("configuration invalid: %w", err)
	}

	volumeEventStore := eventrecorder.NewEventStore(log, opts.Ceph.VolumeEventStoreOptions)

	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		setupLog.Info("Starting volume events garbage collector")
		volumeEventStore.Start(ctx)
		return nil
	})

	supportedClasses, err := vcr.LoadVolumeClassesFile(opts.PathSupportedVolumeClasses)
	if err != nil {
		return fmt.Errorf("failed to load supported volume classes: %w", err)
	}

	classRegistry, err := vcr.NewVolumeClassRegistry(supportedClasses)
	if err != nil {
		return fmt.Errorf("failed to initialize volume class registry: %w", err)
	}

	cephCommandClient, err := ceph.NewCommandClient(conn, opts.Ceph.Pool)
	if err != nil {
		return fmt.Errorf("failed to initialize ceph command client: %w", err)
	}

	var iriServer iriv1alpha1.VolumeRuntimeServer

	setupLog.Info("Configuring volume store", "OmapName", omap.NameVolumes)
	volumeStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*api.Volume]{
		OmapName:       omap.NameVolumes,
		NewFunc:        func() *api.Volume { return &api.Volume{} },
		CreateStrategy: strategy.VolumeStrategy,
		IteratorSize:   opts.Ceph.OmapIteratorSize,
		FieldIndexers: map[string]store.IndexerFunc[*api.Volume]{
			api.VolumeImageId:                       api.SetupVolumeImageIdFieldIndexer,
			api.VolumeSpecSourceOSImageField:        api.SetupVolumeSpecSourceOSImageFieldIndexer,
			api.VolumeSpecSourceSnapshotSourceField: api.SetupVolumeSpecSourceSnapshotFieldIndexer,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to initialize volume store: %w", err)
	}

	volumeEvents, err := event.NewListWatchSource[*api.Volume](
		volumeStore.List,
		volumeStore.Watch,
		event.ListWatchSourceOptions{},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize volume events: %w", err)
	}

	imageStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*api.Image]{
		OmapName:       omap.NameImages,
		NewFunc:        func() *api.Image { return &api.Image{} },
		CreateStrategy: strategy.ImageStrategy,
		IteratorSize:   opts.Ceph.OmapIteratorSize,
		FieldIndexers: map[string]store.IndexerFunc[*api.Image]{
			api.ImageSpecSnapshotSourceField: api.SetupImageSpecSnapshotSourceFieldIndexer,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to initialize image store: %w", err)
	}

	imageEvents, err := event.NewListWatchSource[*api.Image](
		imageStore.List,
		imageStore.Watch,
		event.ListWatchSourceOptions{},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize image events: %w", err)
	}

	snapshotStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*api.Snapshot]{
		OmapName:       omap.NameSnapshots,
		NewFunc:        func() *api.Snapshot { return &api.Snapshot{} },
		CreateStrategy: strategy.SnapshotStrategy,
		IteratorSize:   opts.Ceph.OmapIteratorSize,
		FieldIndexers: map[string]store.IndexerFunc[*api.Snapshot]{
			api.SnapshotSpecImageRefField: api.SetupSnapshotSpecImageRefFieldIndexer,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to initialize snapshot store: %w", err)
	}

	snapshotEvents, err := event.NewListWatchSource[*api.Snapshot](
		snapshotStore.List,
		snapshotStore.Watch,
		event.ListWatchSourceOptions{},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize snapshot events: %w", err)
	}

	setupLog.Info("Configuring os image store", "OmapName", omap.NameOSImages)
	osImageStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*api.OSImage]{
		OmapName:       omap.NameOSImages,
		NewFunc:        func() *api.OSImage { return &api.OSImage{} },
		CreateStrategy: strategy.OSImageStrategy,
		IteratorSize:   opts.Ceph.OmapIteratorSize,
		FieldIndexers: map[string]store.IndexerFunc[*api.OSImage]{
			api.OSImageBaseImageId: api.SetupOSImageBaseImageIdFieldIndexer,
			api.OSImageSnapshotId:  api.SetupOSImageSnapshotIdFieldIndexer,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to initialize os image store: %w", err)
	}

	osImageEvents, err := event.NewListWatchSource[*api.OSImage](
		osImageStore.List,
		osImageStore.Watch,
		event.ListWatchSourceOptions{},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize os image events: %w", err)
	}

	setupLog.Info("Configuring legacy stores")
	legacyImageStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*legacy.Image]{
		OmapName:     omap.LegacyNameVolumes,
		NewFunc:      func() *legacy.Image { return &legacy.Image{} },
		IteratorSize: opts.Ceph.OmapIteratorSize,
	})
	if err != nil {
		return fmt.Errorf("failed to initialize legacy image store: %w", err)
	}

	legacySnapshotStore, err := omap.New(log, conn, opts.Ceph.Pool, omap.Options[*legacy.Snapshot]{
		OmapName:     omap.LegacyNameSnapshots,
		NewFunc:      func() *legacy.Snapshot { return &legacy.Snapshot{} },
		IteratorSize: opts.Ceph.OmapIteratorSize,
	})
	if err != nil {
		return fmt.Errorf("failed to initialize legacy snapshot store: %w", err)
	}

	// Migrate legacy (v1) data before starting the reconcilers. The migration
	// is idempotent, so a restart after a failed migration continues where the
	// last run stopped.
	setupLog.Info("Migrating legacy data")
	migrator, err := migration.NewMigrator(
		log.WithName("migration"),
		legacyImageStore,
		legacySnapshotStore,
		volumeStore,
		imageStore,
		snapshotStore,
		osImageStore,
	)
	if err != nil {
		return fmt.Errorf("failed to initialize legacy migration: %w", err)
	}
	if err := migrator.Run(ctx); err != nil {
		return fmt.Errorf("failed to migrate legacy data: %w", err)
	}

	ociRegistry, err := remote.DockerRegistry()
	if err != nil {
		return fmt.Errorf("failed to initialize OCI registry: %w", err)
	}

	volumeReconciler, err := controllers.NewVolumeReconciler(
		log.WithName("volume-reconciler"),
		ociRegistry,
		snapshotStore,
		imageStore,
		osImageStore,
		volumeStore,
		volumeEvents,
		imageEvents,
		osImageEvents,
		snapshotEvents,
		controllers.VolumeReconcilerOptions{
			WorkerSize: opts.Ceph.WorkerSize,
		},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize volume reconciler: %w", err)
	}

	g.Go(func() error {
		setupLog.Info("Starting volume reconciler")
		if err := volumeReconciler.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start volume reconciler")
			return err
		}
		return nil
	})

	imageReconciler, err := controllers.NewImageReconciler(
		log.WithName("image-reconciler"),
		conn,
		imageStore,
		snapshotStore,
		imageEvents,
		snapshotEvents,
		encryptor,
		volumeEventStore,
		controllers.ImageReconcilerOptions{
			Monitors:            opts.Ceph.Monitors,
			Client:              opts.Ceph.Client,
			Pool:                opts.Ceph.Pool,
			PopulatorBufferSize: opts.Ceph.PopulatorBufferSize,
			WorkerSize:          opts.Ceph.WorkerSize,
		},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize image reconciler: %w", err)
	}

	g.Go(func() error {
		setupLog.Info("Starting image reconciler")
		if err := imageReconciler.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start image reconciler")
			return err
		}
		return nil
	})

	snapshotReconciler, err := controllers.NewSnapshotReconciler(
		log.WithName("snapshot-reconciler"),
		conn,
		snapshotStore,
		imageStore,
		snapshotEvents,
		imageEvents,
		controllers.SnapshotReconcilerOptions{
			Pool:       opts.Ceph.Pool,
			WorkerSize: opts.Ceph.WorkerSize,
		},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize snapshot reconciler: %w", err)
	}

	g.Go(func() error {
		setupLog.Info("Starting snapshot reconciler")
		if err := snapshotReconciler.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start snapshot reconciler")
			return err
		}
		return nil
	})

	osImageReconciler, err := controllers.NewOSImageReconciler(
		log.WithName("os-image-reconciler"),
		conn,
		osImageStore,
		imageStore,
		snapshotStore,
		osImageEvents,
		imageEvents,
		snapshotEvents,
		controllers.OSImageReconcilerOptions{
			Monitors:            opts.Ceph.Monitors,
			Client:              opts.Ceph.Client,
			Pool:                opts.Ceph.Pool,
			PopulatorBufferSize: opts.Ceph.PopulatorBufferSize,
			WorkerSize:          opts.Ceph.WorkerSize,
		},
	)
	if err != nil {
		return fmt.Errorf("failed to initialize os image reconciler: %w", err)
	}

	g.Go(func() error {
		setupLog.Info("Starting os image reconciler")
		if err := osImageReconciler.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start os image reconciler")
			return err
		}
		return nil
	})

	g.Go(func() error {
		setupLog.Info("Starting volume events")
		if err := volumeEvents.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start volume events")
			return err
		}
		return nil
	})

	g.Go(func() error {
		setupLog.Info("Starting image events")
		if err := imageEvents.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start image events")
			return err
		}
		return nil
	})

	g.Go(func() error {
		setupLog.Info("Starting snapshot events")
		if err := snapshotEvents.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start snapshot events")
			return err
		}
		return nil
	})

	g.Go(func() error {
		setupLog.Info("Starting os image events")
		if err := osImageEvents.Start(ctx); err != nil {
			setupLog.Error(err, "failed to start os image events")
			return err
		}
		return nil
	})

	srv, err := volumeserver.New(
		volumeStore,
		osImageStore,
		snapshotStore,
		classRegistry,
		encryptor,
		cephCommandClient,
		volumeserver.Options{
			VolumeEventStore:       volumeEventStore,
			BurstFactor:            opts.Ceph.BurstFactor,
			BurstDurationInSeconds: opts.Ceph.BurstDurationInSeconds,
		},
	)
	if err != nil {
		return fmt.Errorf("error creating server: %w", err)
	}
	iriServer = srv

	g.Go(func() error {
		setupLog.Info("Starting grpc server")
		if err := runGRPCServer(ctx, setupLog, log, iriServer, opts); err != nil {
			setupLog.Error(err, "failed to start grpc server")
			return err
		}
		return nil
	})
	return g.Wait()
}

func runGRPCServer(ctx context.Context, setupLog logr.Logger, log logr.Logger, srv iriv1alpha1.VolumeRuntimeServer, opts Options) error {
	setupLog.V(1).Info("Cleaning up any previous socket")
	if err := common.CleanupSocketIfExists(opts.Address); err != nil {
		return fmt.Errorf("error cleaning up socket: %w", err)
	}

	setupLog.V(1).Info("Start listening on unix socket", "Address", opts.Address)
	l, err := net.Listen("unix", opts.Address)
	if err != nil {
		return fmt.Errorf("failed to listen: %w", err)
	}
	defer func() {
		if err := l.Close(); err != nil {
			setupLog.Error(err, "failed to close listener")
		}
	}()

	grpcSrv := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
			log := log.WithName(info.FullMethod)
			ctx = ctrl.LoggerInto(ctx, log)
			resp, err = handler(ctx, req)
			if err != nil {
				log.Error(err, "Error handling request")
			}
			return resp, err
		}),
	)
	iriv1alpha1.RegisterVolumeRuntimeServer(grpcSrv, srv)

	setupLog.Info("Starting grpc server", "Address", l.Addr().String())
	go func() {
		<-ctx.Done()
		setupLog.Info("Shutting down grpc server")
		grpcSrv.GracefulStop()
		setupLog.Info("Shut down grpc server")
	}()
	if err := grpcSrv.Serve(l); err != nil {
		return fmt.Errorf("error serving grpc: %w", err)
	}
	return nil
}
