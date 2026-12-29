package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/imagegeneration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/folderdialog"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectdeliveryfile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worknote"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// serve runs the work core: it opens the data directory, serves the socket and, when an executor is
// configured, schedules the works beside it. It returns the exit code.
func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs, data := newFlags("serve", stderr)
	mode := fs.String("executor", "", "executor mode: none accepts and records commands and schedules nothing; core runs the works through Core as this host")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore serve: %v\n", err)
		return exitUsage
	}
	if err := checkExecutorMode(*mode, cfg); err != nil {
		say(stderr, "workcore serve: %v\n", err)
		return exitUsage
	}
	imageKey, err := config.LoadWorkCoreImageKey()
	if err != nil {
		say(stderr, "workcore serve: %v\n", err)
		return exitUsage
	}
	var signer machinehttp.Signer
	if *mode == "core" {
		if signer, err = hostSigner(cfg); err != nil {
			say(stderr, "workcore serve: %v\n", err)
			return exitUsage
		}
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	store, err := worksqlite.Open(ctx, cfg.DataDir, clock.NewSystem())
	if err != nil {
		logger.ErrorContext(ctx, "work core did not open its data directory", slog.Any("error", err))
		return exitFailure
	}
	defer func() { _ = store.Close() }()
	if err := openAssistantLane(store, cfg.RequestTimeout, projectRunsOf(cfg)); err != nil {
		logger.ErrorContext(ctx, "work core did not open its assistant lane", slog.Any("error", err))
		return exitUsage
	}
	link, err := coreExecutor(signer, cfg, store)
	if err != nil {
		logger.ErrorContext(ctx, "work core did not build its executor", slog.Any("error", err))
		return exitFailure
	}
	if imageKey != "" {
		link.images = imagegeneration.NewOpenAI(imageKey)
	}
	exec, reg, proj, asm := link.exec, link.reg, link.proj, link.asm
	// The rebind and the assembly registration need the link to Core, which exists only with an executor; without it
	// the operations are refused.
	var rebinder workapi.Rebinder
	if proj != nil {
		rebinder = workruntime.NewRebind(store, store, proj)
	}
	notes := workruntime.NewNotes()
	register := workruntime.NewRegisterWork(store)
	var assemblies *workruntime.RegisterAssembly
	if asm != nil {
		assemblies = workruntime.NewRegisterAssembly(asm, register, store, store, folderPolicy(cfg)).WithRoleTools(store).WithNames(store)
	}
	deps := depsOf(store, rebinder, register, assemblies, cfg, notes, link)
	creationHost, err := config.LoadWorkCreationHost()
	if err != nil {
		logger.ErrorContext(ctx, "work core did not read its creation settings", slog.Any("error", err))
		return exitUsage
	}
	creations, err := creationsOf(link, cfg, creationHost.Poll, store, assemblies, logger)
	if err != nil {
		logger.ErrorContext(ctx, "work core did not build its creations", slog.Any("error", err))
		return exitFailure
	}
	server, err := workapi.Listen(ctx, cfg.SocketPath(), deps, cfg.RequestTimeout)
	if err != nil {
		logger.ErrorContext(ctx, "work core did not start its socket", slog.Any("error", err))
		return exitFailure
	}
	defer func() { _ = server.Close() }()
	logger.InfoContext(ctx, "work core serving", slog.String("executor", *mode))
	if err := serveAll(ctx, server, store, exec, reg, proj, cfg, notes, creations, assemblies, link.policies, logger); err != nil {
		logger.ErrorContext(ctx, "work core stopped", slog.Any("error", err))
		return exitFailure
	}
	logger.InfoContext(ctx, "work core stopped")
	return exitOK
}

// socketDeps returns the use cases the socket serves over the store. rebinder and asm are nil without a link to Core.
func socketDeps(store *worksqlite.Store, rebinder workapi.Rebinder, asm workruntime.AssemblySource, cfg config.WorkCoreConfig, notes *workruntime.Notes) workapi.Deps {
	register := workruntime.NewRegisterWork(store)
	var assemblies *workruntime.RegisterAssembly
	if asm != nil {
		assemblies = workruntime.NewRegisterAssembly(asm, register, store, store, folderPolicy(cfg)).WithRoleTools(store).WithNames(store)
	}
	return depsOf(store, rebinder, register, assemblies, cfg, notes, hostLink{})
}

// depsOf returns the use cases of the socket over the given registration and assembly registration. The assembly
// registration is shared with the creations, so a work built from a creation and one registered by the owner take the
// same lock. assemblies is nil without a link to Core.
func depsOf(store *worksqlite.Store, rebinder workapi.Rebinder, register *workruntime.RegisterWork, assemblies *workruntime.RegisterAssembly, cfg config.WorkCoreConfig, notes *workruntime.Notes, link hostLink) workapi.Deps {
	var registrar workapi.AssemblyRegistrar
	if assemblies != nil {
		registrar = assemblies
	}
	roleExecutor := demandExecutor{DataDir: cfg.DataDir}
	if cfg.HostID != "" && cfg.PersonalKeyRoot != "" && cfg.VaultKeyID == config.DeviceVaultID {
		roleExecutor.Registry = personalkey.NewVariableRegistry(cfg.PersonalKeyRoot, cfg.HostID, nil)
	}
	// One scenario answers work_tool and the Telegram write gate of the host: both read the same tools journal and audience.
	resources := resourcesOf(store, cfg)
	workspace := workspaceOf(store, cfg, resources)
	roleTools := workruntime.NewRoleToolCalls(store, store, store, roleExecutor, clock.NewSystem(), ownerHome()).
		WithWorkAudience(link.policies).WithRoleCommandConsent(link.policies).WithProjectWorkspace(workspace).
		WithGitHub(link.github).WithServices(link.services).WithImages(link.images)
	resultChecks := resultChecksOf(store, cfg, workspace).WithRoleCommandConsent(link.policies)
	return workapi.Deps{
		Commands:            workruntime.NewCommand(store).WithTrialTrees(projectTreesOf(cfg)).WithClock(clock.NewSystem()).WithAttemptFacts(attemptFactsOf(store, link.exec)),
		Registrar:           register,
		Rebinder:            rebinder,
		States:              store,
		Transcripts:         store,
		Catalog:             store,
		Assemblies:          registrar,
		Duty:                workruntime.NewDuty(store),
		Timers:              workruntime.NewTimerScheduler(store, store, clock.NewSystem()),
		AgentPosts:          workruntime.NewAgentPost(store).WithClock(clock.NewSystem()),
		LocalPlans:          workruntime.NewLocalPlans(store),
		LocalChat:           localchat.New(store),
		LocalDiscussion:     localdiscussion.New(store),
		Workspaces:          workspace,
		Shells:              resources,
		WorkFolders:         store,
		FolderSet:           workruntime.NewSetWorkFolder(store, store, folderPolicy(cfg)),
		FolderShow:          workruntime.NewShowWorkFolder(store),
		Notes:               notes,
		ParticipantSkills:   workruntime.NewSkills(store).WithClock(clock.NewSystem()).WithRoleTools(store).WithResultChecks(resultChecks).WithBatchVersions(batchChecksOf(store, cfg)).WithProjectWorkspace(workspace).WithExchangeAudience(link.policies),
		Tools:               workruntime.NewToolAdmin(store, clock.NewSystem()),
		ParticipantTools:    roleTools,
		ParticipantTelegram: roleTools,
		AssistantActs:       assistantActsOf(store, link.github),
	}
}

// ownerHome is the home directory of the owner, where a tool of a role runs for a work with no folder; empty when it cannot be
// found, and then such a tool is not started.
func ownerHome() string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return home
}

// hostLink is the link of this computer to Core: the executor, the registrar, the projector and the assembly source of
// the works, and the signed client they share. Every field is nil when there is no signer (mode none).
type hostLink struct {
	exec   workstate.Executor
	reg    workstate.Registrar
	proj   workstate.Projector
	asm    workruntime.AssemblySource
	client *machinehttp.Client
	// policies reads live audience and command decisions from Core. It is nil without a signer.
	policies workPolicySource
	github   workruntime.GitHubReader
	services workruntime.ServiceReader
	images   ports.ImageGenerator
}

// coreExecutor returns the link for the signer of this host, or an empty link when there is no signer (mode none). The
// same bridge serves the executor, the registrar and the projector; it registers each work with the folder mode the
// store holds for it (modeBridge) and with the open creation attempt of the work (IMPL-067 B5a). The registrar marks
// the attempt registered, or the work abandoned when Core closes the attempt (CreationRegistrar).
func coreExecutor(signer machinehttp.Signer, cfg config.WorkCoreConfig, store *worksqlite.Store) (hostLink, error) {
	if signer == nil {
		return hostLink{}, nil
	}
	client := machinehttp.NewClient(cfg.OrchURL, cfg.BridgeTimeout, signer)
	opts := []workbridge.Option{workbridge.WithCreationAttempts(store), workbridge.WithHeldTimeout(cfg.BridgeTimeout)}
	if assistantLaneOf(store) != nil {
		// The local assistant lane takes typed commands: the poll asks for them and checks every answer (IMPL-083 phase 4).
		opts = append(opts, workbridge.WithTypedWork())
	}
	bridge, err := newModeBridge(client, cfg.HostID, store, store, opts...)
	if err != nil {
		return hostLink{}, fmt.Errorf("build work bridge: %w", err)
	}
	reg := workruntime.NewCreationRegistrar(bridge, store, store)
	return hostLink{
		exec: bridge, reg: reg, proj: bridge, client: client,
		asm:      &assemblyClient{client: client, host: cfg.HostID},
		policies: &workPolicyClient{RoleCommandConsent: bridge.plain, client: client, host: cfg.HostID},
		github:   &githubClient{client: client, host: cfg.HostID},
		services: &serviceClient{client: client.WithoutRedirects(), host: cfg.HostID},
	}, nil
}

// serveAll runs the socket server, and beside it the scheduler when an executor is configured, and the projection
// loops (the push and the site commands) when a projector is, and the creations loop when there is one. It returns when ctx ends or when one of them fails.
func serveAll(ctx context.Context, server *workapi.Server, store *worksqlite.Store, exec workstate.Executor, reg workstate.Registrar, proj workstate.Projector, cfg config.WorkCoreConfig, notes *workruntime.Notes, creations *creationLoop, assemblies *workruntime.RegisterAssembly, policies workPolicySource, logger *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	if exec != nil {
		resultsOf(store, cfg, logger).WithTrialDecisions(policies)
	}
	wg.Go(func() { errs <- server.Serve(ctx) })
	wg.Go(func() { errs <- runLocalPlans(ctx, workruntime.NewLocalPlans(store), localchat.New(store), logger) })
	wg.Go(func() { errs <- runMeetings(ctx, cfg.DataDir, store, logger) })
	wg.Go(func() { errs <- runProjects(ctx, cfg.DataDir, store, logger) })
	if exec != nil {
		runManagedWorkLoops(ctx, &wg, errs, store, exec, reg, proj, cfg, notes, creations, assemblies, policies, logger)
	}
	first := <-errs
	cancel()
	wg.Wait()
	return first
}

func runManagedWorkLoops(ctx context.Context, wg *sync.WaitGroup, errs chan<- error, store *worksqlite.Store, exec workstate.Executor, reg workstate.Registrar, proj workstate.Projector, cfg config.WorkCoreConfig, notes *workruntime.Notes, creations *creationLoop, assemblies *workruntime.RegisterAssembly, policies workPolicySource, logger *slog.Logger) {
	// The note of every work with a folder is kept in the folder of its project (IMPL-071 Z7): once a minute and at the stop.
	wg.Go(func() { errs <- runNotes(ctx, store, cfg, logger) })
	// The attempts whose run Core reported as changed reach the reconciliation queue on attempts; the commits of the store wake the
	// scheduler on changes and wake the push beside it (IMPL-083 phase 2, design D8 and D9).
	attempts := make(chan workruntime.AttemptPoints)
	coverage := &heldRunCoverage{}
	wg.Go(func() {
		errs <- runSchedulerWithNotes(ctx, store, exec, reg, cfg, notes, policies, schedWakes{changes: store.Changes(), attempts: attempts, coverage: coverage}, logger)
	})
	if waits, ok := proj.(runsWaiter); ok {
		if cfg.BridgeTimeout <= config.WorkHoldWriteTimeout {
			logger.WarnContext(ctx, "Work bridge timeout is too short for held requests; polling without holds",
				slog.Duration("bridge_timeout", cfg.BridgeTimeout))
		} else {
			wg.Go(func() {
				if err := runRunsWait(ctx, store, waits, attempts, clock.NewSystem(), logger, coverage); err != nil {
					errs <- err
				}
			})
		}
	}
	// What the copies hold for the folders of the owner (IMPL-122, D-224 item 5).
	wg.Go(func() { errs <- runResults(ctx, store, cfg, logger) })
	// The checks of the batches (IMPL-072 A6, A7) run their programs beside the scheduler, so a long check never holds a turn back.
	wg.Go(func() { errs <- runBatchChecks(ctx, store, cfg, policies, logger) })
	// The local assistant lane offers the Starts of the representative to the Host and watches them (IMPL-083 phase 4); it runs
	// with the scheduler that reserves them.
	if lane := assistantLaneOf(store); lane != nil {
		if dispatch, ok := lane.dispatch.(*workruntime.AssistantDispatch); ok {
			dispatch.WithProjectAudience(policies)
		}
		wg.Go(func() { errs <- runAssistantLane(ctx, lane, logger) })
	}
	if proj != nil {
		wg.Go(func() { errs <- runPush(ctx, store, proj, reg, cfg, store.PushChanges(), logger) })
		wg.Go(func() { errs <- runCommands(ctx, store, proj, assemblies, cfg, logger, policies) })
		if assemblies != nil {
			wg.Go(func() { errs <- runToolRefresh(ctx, assemblies, logger) })
		}
		// The folder requests of the owner's site (IMPL-070, D-127) travel the same link as the site commands.
		if link, ok := proj.(workstate.FolderLink); ok {
			wg.Go(func() { errs <- runFolders(ctx, store, link, cfg, logger) })
		}
	}
	if creations != nil {
		wg.Go(func() { errs <- creations.run(ctx, logger) })
	}
}

// schedWakes are the wake channels of the scheduler beside its tickers (IMPL-083 phase 2, design D8): changes receives after a commit that
// wrote the journal or the outbox, and attempts receives the attempts whose run Core reported as changed. A nil channel never fires.
type schedWakes struct {
	changes  <-chan struct{}
	attempts <-chan workruntime.AttemptPoints
	coverage *heldRunCoverage
}

// runScheduler recovers the works once after the start, then schedules the ready items, delivers the outbox and
// reconciles the accepted attempts on the configured intervals until ctx ends. It runs only with an executor.
// Outbox passes run in order on one worker beside the scheduler.
func runScheduler(ctx context.Context, store *worksqlite.Store, exec workstate.Executor, reg workstate.Registrar, cfg config.WorkCoreConfig, logger *slog.Logger) error {
	return runSchedulerWithNotes(ctx, store, exec, reg, cfg, workruntime.NewNotes(), nil, schedWakes{}, logger)
}

// runSchedulerWithNotes is runScheduler with the notes the state shows: the delivery notes why the executor holds a
// request, such as a missing capability of the computer, and the socket server reads the same notes. The policy source provides
// the current consent for foreign checks and the audience for exchanges.
func runSchedulerWithNotes(ctx context.Context, store *worksqlite.Store, exec workstate.Executor, reg workstate.Registrar, cfg config.WorkCoreConfig, notes *workruntime.Notes, policies workPolicySource, wakes schedWakes, logger *slog.Logger) error {
	// The Bridge grants come from the executor itself: the run id recorder that wraps it below does not pass them on (IMPL-083 phase 4 L1).
	grants, routedGrants := exec.(workruntime.BridgeGrants)
	exec = runIDRecorder{Executor: exec, store: store, logger: logger}
	hostClock := clock.NewSystem()
	// The acceptance of a part of a batch with checks is compared with the version of the tree the checks passed on (IMPL-072 A7.5).
	resources := resourcesOf(store, cfg)
	workspace := workspaceOf(store, cfg, resources)
	deliveryChecks := resultChecksOf(store, cfg, workspace).WithRoleCommandConsent(policies)
	// What this computer knows of an attempt that was cut off decides whether the team goes on by itself (D-245).
	facts := attemptFactsOf(store, exec)
	interrupted := workruntime.NewInterrupted(workspace, facts, resultGit())
	results := workruntime.NewRecordResult(store).WithProjectJournal(policies, projectRunsOf(cfg)).WithClock(hostClock).WithBatchVersions(batchChecksOf(store, cfg)).WithProjectWorkspace(workspace).
		WithProjectDeliveryChecks(deliveryChecks).WithAttemptFacts(facts)
	reconcile := workruntime.NewReconcile(store, store, exec, results)
	dispatch := workruntime.NewDispatch(reconcile, hostClock, logger).
		WithRunCoverage(wakes.coverage.covers).
		WithSafetyDeferralLimit(cfg.BridgeTimeout).
		WithCurrentRun(func(ctx context.Context, ref workruntime.AttemptRef) (bool, error) {
			return currentOpenRun(ctx, store, ref)
		})
	// The work core has no telemetry boot on the host, so the nil telemetry writes the stage records and observes no metric.
	stage := func(ctx context.Context, s workruntime.TurnStage) {
		(*telemetry.Telemetry)(nil).TurnStage(ctx, logger, telemetry.TurnStageFields{Surface: s.Surface, Route: s.Route, Stage: s.Stage, Attrs: s.Attrs})
	}
	deliver := workruntime.NewDeliver(store, store, reg, dispatch.DeliveryExecutor(), results).WithNotes(notes).WithClock(hostClock).WithGate(resources).WithExchangeAudience(policies).WithStage(stage).WithProjectDeliveryChecks(deliveryChecks).WithInterrupted(interrupted)
	ids := idgen.NewRandom()
	schedule := workruntime.NewSchedule(store, ids).WithProjectAudience(policies).WithClock(hostClock).WithJournal(store).WithRepoDocs(workruntime.NewRepoDocs(store)).WithRoleTools(workruntime.NewRoleToolNotes(store)).WithTeam(store).WithStack(newProjectKit().InspectStack).WithStage(stage).WithLogger(logger).WithFirstGrantBackoff(cfg.ScheduleInterval).WithProjectDeliveryChecks(deliveryChecks).WithInterrupted(interrupted).WithRuns(projectRunsOf(cfg))
	if routedGrants {
		// A routed Work takes its Bridge run keys from Core's grants (IMPL-083 phase 4 L1).
		schedule.WithBridgeGrants(grants)
		// The same grant tells the local lane that Core rotated a Work to a later route epoch (IMPL-083 phase 4).
		if lane := assistantLaneOf(store); lane != nil && lane.route != nil {
			lane.route.WithScopeRefresh(scopeRefresh(store, grants))
		}
	}
	// The reconciliation of the accepted attempts is a queue beside the scheduler (IMPL-083 phase 2, design fix C): its owner takes the point
	// signals of the runs wait and the safety candidates of the reconciliation pass, and its workers ask Core, so a slow call never holds
	// the scheduler.
	// The video tools come with the core (D-196): an installed program fetches its pinned set in the background once.
	startVideoTools(ctx, logger)
	dispCtx, dispCancel := context.WithCancel(ctx)
	dispExit := make(chan struct{})
	var dispErr error
	go func() {
		dispErr = dispatch.Run(dispCtx, wakes.attempts)
		close(dispExit)
	}()
	deliveryWake := make(chan struct{}, 1)
	deliveryExit := make(chan struct{})
	var deliveryErr error
	startup := func(ctx context.Context) error {
		works, err := store.Works(ctx)
		if err != nil {
			return fmt.Errorf("list works: %w", err)
		}
		if err := dispatch.Startup(ctx, works); err != nil {
			return fmt.Errorf("queue startup reconciliation: %w", err)
		}
		return nil
	}
	go func() {
		defer close(deliveryExit)
		deliveryErr = runScheduledDelivery(dispCtx, workruntime.NewRecover(store, exec, deliver, results), deliver, startup, deliveryWake, logger)
	}()
	defer func() {
		dispCancel()
		<-dispExit
		<-deliveryExit
	}()
	tick := workruntime.NewTick(store, ids, hostClock).WithProjectDeliveryChecks(deliveryChecks)
	timers := workruntime.NewTimerScheduler(store, store, hostClock)
	scheduleTick := time.NewTicker(cfg.ScheduleInterval)
	defer scheduleTick.Stop()
	deliverTick := time.NewTicker(cfg.DeliverInterval)
	defer deliverTick.Stop()
	reconcileTick := time.NewTicker(cfg.ReconcileInterval)
	defer reconcileTick.Stop()
	// The resources of the works (D-143): what a restart or a lost answer left is settled once after the start and then every minute.
	recoverResources(ctx, resources, logger)
	if err := dispatchTimers(ctx, timers, logger); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	resourceTick := time.NewTicker(resourceInterval)
	defer resourceTick.Stop()
	// The calls of Telegram tools of the ended writes are pruned once an hour (IMPL-084 R14, D-191 item 6).
	telegramCallsTick := time.NewTicker(time.Hour)
	defer telegramCallsTick.Stop()
	wakeDelivery := func() {
		select {
		case deliveryWake <- struct{}{}:
		default:
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-resourceTick.C:
			recoverResources(ctx, resources, logger)
		case <-scheduleTick.C:
			if err := dispatchTimers(ctx, timers, logger); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			scheduleAll(ctx, store, schedule, logger)
		case <-deliverTick.C:
			wakeDelivery()
		case <-wakes.changes:
			// A commit wrote the journal or the outbox: the ready attempts are scheduled and the outbox delivered at once (design D8).
			scheduleAll(ctx, store, schedule, logger)
			wakeDelivery()
		case <-deliveryExit:
			if ctx.Err() != nil {
				return nil
			}
			return deliveryErr
		case <-dispExit:
			// The queue stops with ctx, or with a store failure that stops the scheduler too.
			if dispErr != nil && ctx.Err() == nil {
				return fmt.Errorf("reconcile accepted attempts: %w", dispErr)
			}
			return nil
		case <-telegramCallsTick.C:
			pruneTelegramCalls(ctx, store, hostClock.Now(), logger)
		case <-reconcileTick.C:
			if err := reconcileAll(ctx, store, dispatch, tick, logger); err != nil {
				if ctx.Err() != nil {
					// A pass cut short by the end of ctx is a normal stop, not a store failure.
					return nil
				}
				return err
			}
		}
	}
}

// telegramCallsRetention is how long the calls of Telegram tools are kept once their write has ended (D-191 item 6: 14 days).
const telegramCallsRetention = 14 * 24 * time.Hour

// telegramCallsBatch bounds the calls one pass removes.
const telegramCallsBatch = 500

// pruneTelegramCalls removes the calls of Telegram tools of the ended writes that are older than the retention, a batch at a time. A failure
// is logged and tried again at the next hour.
func pruneTelegramCalls(ctx context.Context, store *worksqlite.Store, now time.Time, logger *slog.Logger) {
	removed, err := store.PruneSettledTelegramCalls(ctx, now.Add(-telegramCallsRetention).UnixMilli(), telegramCallsBatch)
	if err != nil {
		if ctx.Err() == nil {
			logger.WarnContext(ctx, "telegram tool calls prune failed", slog.Any("error", err))
		}
		return
	}
	if removed > 0 {
		logger.InfoContext(ctx, "telegram tool calls past retention removed", slog.Int64("calls", removed))
	}
}

// runScheduledDelivery owns recovery and every outbox pass, including the usual result recording and ACK.
func runScheduledDelivery(ctx context.Context, recovery *workruntime.Recover, deliver *workruntime.Deliver, startup func(context.Context) error, wake <-chan struct{}, logger *slog.Logger) error {
	if _, err := recovery.Execute(ctx, nil); err != nil {
		return fmt.Errorf("recover works: %w", err)
	}
	if err := startup(ctx); err != nil {
		return err
	}
	held := newFailureLog()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
			res, err := deliver.Execute(ctx)
			if err != nil {
				return fmt.Errorf("deliver outbox: %w", err)
			}
			held.log(ctx, logger, res.Failed)
		}
	}
}

// dispatchTimers runs one bounded pass of local one-shot duty timers. This is called only from the scheduler, which
// serveAll starts in --executor=core mode; --executor=none keeps recording timers without delivering them.
func dispatchTimers(ctx context.Context, timers *workruntime.TimerScheduler, logger *slog.Logger) error {
	result, err := timers.DispatchDue(ctx)
	if err != nil {
		return fmt.Errorf("dispatch duty timers: %w", err)
	}
	if result.Failed > 0 {
		logger.WarnContext(ctx, "duty timer dispatch reached a terminal refusal", slog.Int("count", result.Failed))
	}
	return nil
}

// failureLog logs a request that the executor holds only when its reason changes, so a work that waits for a capability
// of the computer (B4 item 14) says so once and not on every delivery pass.
type failureLog struct {
	last map[string]string
}

// newFailureLog returns an empty log.
func newFailureLog() *failureLog { return &failureLog{last: map[string]string{}} }

// log writes the failures whose text differs from the one logged for the same execution request, and forgets the requests
// that no longer fail.
func (f *failureLog) log(ctx context.Context, logger *slog.Logger, failures []workruntime.DeliveryFailure) {
	now := make(map[string]string, len(failures))
	for _, fail := range failures {
		key := fail.WorkID + "/" + fail.ExecutionRequestID
		now[key] = fail.Err
		if f.last[key] == fail.Err {
			continue
		}
		logger.WarnContext(ctx, "executor call failed; asked again by a later pass",
			slog.String("pass", "deliver"), slog.String("work", fail.WorkID),
			slog.String("execution_request", fail.ExecutionRequestID), slog.String("error", fail.Err))
	}
	f.last = now
}

// reconcileAll queues the accepted open attempts of every registered work for the reconciliation queue, and then reconsiders the
// waits whose time came with the time of the host clock (IMPL-067 10B). The queue asks the executor beside the scheduler, and it logs
// and asks again a failed call on a later pass. Only a failure of the local store is returned, and it stops the scheduler, because the
// attempts then cannot be told apart from the store. The Telegram grants of each work are settled before its waits; a failure there is
// logged and does not stop the waits.
func reconcileAll(ctx context.Context, store *worksqlite.Store, dispatch *workruntime.Dispatch, tick *workruntime.Tick, logger *slog.Logger) error {
	works, err := store.Works(ctx)
	if err != nil {
		return fmt.Errorf("list works for reconciliation: %w", err)
	}
	if err := dispatch.Safety(ctx, works); err != nil {
		return fmt.Errorf("reconcile accepted attempts: %w", err)
	}
	settleTelegramGrants(ctx, works, tick.SweepTelegram, logger)
	for _, id := range works {
		if _, err := tick.Execute(ctx, id); err != nil {
			if work.IsRefusal(err) {
				logger.WarnContext(ctx, "the work refused the reconsideration of its waits", slog.String("work", id), slog.Any("error", err))
				continue
			}
			return fmt.Errorf("reconsider the waits of work %q: %w", id, err)
		}
	}
	return nil
}

// settleTelegramGrants runs the sweep of the Telegram grants of each work, in the order given. A failure of one work is logged and the
// others go on, so a store error for one work does not stop the others; a cancelled context ends the pass.
func settleTelegramGrants(ctx context.Context, works []string, sweep func(context.Context, string) error, logger *slog.Logger) {
	for _, id := range works {
		if ctx.Err() != nil {
			return
		}
		if err := sweep(ctx, id); err != nil {
			logger.ErrorContext(ctx, "settle the telegram grants of a work", slog.String("work", id), slog.Any("error", err))
		}
	}
}

// scheduleAll asks every registered work for its ready attempts, in the order of the store. A failure
// of one work is logged and the others go on.
func scheduleAll(ctx context.Context, store *worksqlite.Store, schedule *workruntime.Schedule, logger *slog.Logger) {
	works, err := store.Works(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "list works for scheduling", slog.Any("error", err))
		return
	}
	for _, id := range works {
		if _, err := schedule.Execute(ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem}); err != nil {
			logger.ErrorContext(ctx, "schedule work", slog.String("work", id), slog.Any("error", err))
		}
	}
}

// runPush pushes the journal of every registered work to Core on each push interval (IMPL-067 B3b). An empty push keeps
// the connection alive when nothing is new. A failure of Core is logged and asked again on the next tick; a failure of
// the local store stops the loop.
func runPush(ctx context.Context, store *worksqlite.Store, proj workstate.Projector, reg workstate.Registrar, cfg config.WorkCoreConfig, changes <-chan struct{}, logger *slog.Logger) error {
	push := workruntime.NewPushEvents(store, store, reg, proj).WithCreationReconciliation(store, clock.NewSystem()).
		WithRefusalBackoff(clock.NewSystem())
	blocked := make(map[string]bool)
	select {
	case <-changes: // The startup pass includes any journal writes that already woke this loop.
	default:
	}
	if err := pushAll(ctx, store, push, blocked, logger); err != nil && ctx.Err() == nil {
		return err
	}
	tick := time.NewTicker(cfg.PushInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := pushAll(ctx, store, push, blocked, logger); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		case <-changes:
			// A commit wrote the journal: the push goes at once, and the tick stays as the keep-alive and the retry (design D9).
			if err := pushAll(ctx, store, push, blocked, logger); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}

// pushParallel bounds the works one push pass pushes at once. Core answers a push only after it asked Messenger who reads the conversation of
// the work when the batch carries the words of an exchange (IMPL-072 A8), up to the timeout of that call: pushing the works side by side keeps a
// slow answer for one work from holding the export of the others, while each work still pushes its own journal in order.
const pushParallel = 4

// pushAll runs one push pass over every registered work, up to pushParallel works at once; the outcomes are read in the order of the store. A
// work bound to another host is logged once, when it becomes blocked. The first local failure, in that order, stops the loop after the pass.
func pushAll(ctx context.Context, store *worksqlite.Store, push *workruntime.PushEvents, blocked map[string]bool, logger *slog.Logger) error {
	works, err := store.Works(ctx)
	if err != nil {
		return fmt.Errorf("list works for push: %w", err)
	}
	type result struct {
		out workruntime.PushOutcome
		err error
	}
	results := make([]result, len(works))
	slots := make(chan struct{}, pushParallel)
	var wg sync.WaitGroup
	for i, id := range works {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			out, err := push.Execute(ctx, id)
			results[i] = result{out: out, err: err}
		}()
	}
	wg.Wait()
	for i, id := range works {
		out, err := results[i].out, results[i].err
		if err != nil {
			return fmt.Errorf("push work %q: %w", id, err)
		}
		if out.Blocked {
			if !blocked[id] {
				blocked[id] = true
				logger.WarnContext(ctx, "work is bound to another host; pushes stop until the owner rebinds it", slog.String("work", id))
			}
			continue
		}
		delete(blocked, id)
		if out.Remote != nil {
			logger.WarnContext(ctx, "push to core failed; asked again after a pause",
				slog.String("work", id), slog.String("error", out.Remote.Error()))
		}
	}
	return nil
}

// runFolders serves the folder requests that the owner's site puts to this computer through Core (IMPL-070, D-127): it
// polls on the command poll interval, and on WORKCORE_FOLDER_POLL_ACTIVE for as long as Core says an owner is waiting for
// answers, so a path typed into the picker is completed in a fraction of a second. A failure of Core is logged when its
// text changes and asked again by the next poll. It returns when ctx ends, after the dialogs it opened are closed.
func runFolders(ctx context.Context, store *worksqlite.Store, link workstate.FolderLink, cfg config.WorkCoreConfig, logger *slog.Logger) error {
	git := gitbox.New(config.GitEnvironment())
	kit := newProjectKit()
	uc := workruntime.NewFolderRequests(link, store, store, folderPolicy(cfg), folderdialog.New()).
		WithStack(kit.InspectStack).
		WithProjectBrief(cfg.HostID, store, kit, projectRunsOf(cfg)).
		WithRoleTools(workruntime.NewToolAdmin(store, clock.NewSystem())).
		WithBox(git).
		// The notes of earlier works (IMPL-071 Z7): offered with the listing of a folder, started from in a box, and their writing reported.
		WithNotes(worknote.New(git, clock.NewSystem().Now), store, store, git).
		WithBoxPreview(resourcesOf(store, cfg)).
		WithResults(resultsOf(store, cfg, logger)).
		WithLogger(logger)
	defer uc.Wait()
	wait, lastFailure := cfg.CommandPoll, ""
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		out, err := uc.Execute(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("serve folder requests: %w", err)
		}
		switch {
		case out.Remote == nil:
			lastFailure = ""
		case out.Remote.Error() != lastFailure && ctx.Err() == nil:
			lastFailure = out.Remote.Error()
			logger.WarnContext(ctx, "folder requests: core call failed; asked again by the next poll", slog.String("error", lastFailure))
		}
		wait = cfg.CommandPoll
		if out.Active {
			wait = cfg.FolderPollActive
		}
	}
}

// runNotes writes the notes of the works into their folders once every workruntime.NoteWriteInterval and, after ctx ended, once more with
// every interval waived, so a stop leaves the notes at the last journal (IMPL-071 Z7). A failure of one note is recorded in the status of its work;
// a failure of the store is logged and the pass is asked again at the next tick. It returns when the last pass is done.
func runNotes(ctx context.Context, store *worksqlite.Store, cfg config.WorkCoreConfig, logger *slog.Logger) error {
	git := gitbox.New(config.GitEnvironment())
	hostClock := clock.NewSystem()
	writer := workruntime.NewWorkNoteWriter(store, worknote.New(git, hostClock.Now), git, folderPolicy(cfg), hostClock).WithBoxes(git)
	pass := func(ctx context.Context, final bool) {
		if _, err := writer.Execute(ctx, final); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "notes of works: a pass failed; asked again at the next tick", slog.String("error", err.Error()))
		}
	}
	tick := time.NewTicker(workruntime.NoteWriteInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			pass(stop, true)
			cancel()
			return nil
		case <-tick.C:
			pass(ctx, false)
		}
	}
}

// attemptFactsOf reads what this computer knows of an attempt that was cut off; exec is nil without a link to Core.
func attemptFactsOf(store *worksqlite.Store, exec workstate.Executor) *workruntime.AttemptFacts {
	hostClock := clock.NewSystem()
	return workruntime.NewAttemptFacts(store, store, exec, func() int64 { return hostClock.Now().UnixMilli() })
}

func workspaceOf(store *worksqlite.Store, cfg config.WorkCoreConfig, resources *workruntime.BoxResources) *workruntime.Workspace {
	return workruntime.NewWorkspace(store, folderPolicy(cfg)).WithGate(resources).
		WithProjectBoxes(store, resources, gitbox.New(config.GitEnvironment()))
}

func resultChecksOf(store *worksqlite.Store, cfg config.WorkCoreConfig, workspace *workruntime.Workspace) *workruntime.ResultChecks {
	return workruntime.NewResultChecks(store, store, roletoolrun.Executor{}, clock.NewSystem(), ownerHome()).
		WithProjectWorkspace(workspace).WithProjectDelivery(projectdeliveryfile.New(cfg.DataDir))
}

// batchChecksOf wires the checks of the batches of this computer to the store, the executor of the tools and the digest of the tree.
func batchChecksOf(store *worksqlite.Store, cfg config.WorkCoreConfig) *workruntime.BatchChecks {
	return workruntime.NewBatchChecks(store, store, store, store, roletoolrun.Executor{}, gitbox.New(config.GitEnvironment()), clock.NewSystem(), ownerHome()).
		WithProjectWorkspace(workspaceOf(store, cfg, resourcesOf(store, cfg)))
}

// runBatchChecks runs the checks of the batches of every registered work once every workruntime.BatchCheckInterval (IMPL-072 A6, A7):
// one pass at a time, so no two runs of a batch overlap. A failure of one work is logged and asked again at the next pass; the loop ends
// with ctx, and a check it cut short is found after the restart as not run.
func runBatchChecks(ctx context.Context, store *worksqlite.Store, cfg config.WorkCoreConfig, consent workruntime.RoleCommandConsent, logger *slog.Logger) error {
	checks := batchChecksOf(store, cfg).WithRoleCommandConsent(consent)
	tick := time.NewTicker(workruntime.BatchCheckInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			works, err := store.Works(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("list works for the checks of the batches: %w", err)
			}
			for _, id := range works {
				if _, err := checks.Execute(ctx, id); err != nil && ctx.Err() == nil {
					logger.WarnContext(ctx, "checks of the batches: a pass failed; asked again at the next tick", slog.String("work", id), slog.String("error", err.Error()))
				}
			}
		}
	}
}

// The first pass over the works whose commands an earlier program registered waits until this program has told Core what it can do.
const (
	toolRefreshDelay = 30 * time.Second
	toolRefreshEvery = 5 * time.Minute
)

// runToolRefresh brings the commands of the roles into the works that already ran when this program was updated (D-233 item 5).
func runToolRefresh(ctx context.Context, assemblies *workruntime.RegisterAssembly, logger *slog.Logger) error {
	wait := time.NewTimer(toolRefreshDelay)
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wait.C:
		}
		if err := assemblies.RefreshTools(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "commands of the roles not read again; tried again later", slog.Any("error", err))
		}
		wait.Reset(toolRefreshEvery)
	}
}

// runCommands applies the site commands that Core leases to this host (IMPL-067 B3b). Core holds each poll until a command is ready or
// workbridgev1.MaxWaitMS passes (IMPL-083 phase 2, design D4): the loop asks again at once after a command or a held empty answer, and
// pauses for the command poll interval after a failure or an empty answer that came sooner. A failure of Core leaves the commands
// leased; a failure of the local store stops the loop.
func runCommands(ctx context.Context, store *worksqlite.Store, proj workstate.Projector, assemblies *workruntime.RegisterAssembly, cfg config.WorkCoreConfig, logger *slog.Logger, policies workPolicySource) error {
	// The registration of an assembly revision is the one the socket and the creations use, so every registration of this
	// computer runs under its one mutex; the site command apply_team (IMPL-070, D-133) goes through it.
	polls := &pollCounter{Projector: proj}
	exec, _ := proj.(workstate.Executor) // one link to Core serves the commands and the runs
	site := workruntime.NewSiteCommands(store, store, polls).WithProjectAudience(policies).WithClock(clock.NewSystem()).WithTeam(assemblies).WithAttemptFacts(attemptFactsOf(store, exec)).WithResources(resourcesOf(store, cfg)).WithResults(resultsOf(store, cfg, logger))
	if lane := assistantLaneOf(store); lane != nil {
		site = site.WithAssistantIntake(lane.intake).WithAssistantRoute(lane.route, logger)
	}
	return commandLoop(ctx, site, polls, cfg.CommandPoll, time.Duration(workbridgev1.MaxWaitMS)*time.Millisecond, clock.NewSystem(), logger)
}
