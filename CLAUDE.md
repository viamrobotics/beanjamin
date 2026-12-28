# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Repository overview

`viam:beanjamin` is a Viam module that automates a Viam OK-1 arm to prepare espresso. The repo ships two deployables:

- A Go **Viam module** (`cmd/module/main.go`) registering nine models — see `meta.json` and `README.md` for the full list and per-model configuration docs. The headline model is `viam:beanjamin:coffee` (generic service) which orchestrates the full brew cycle.
- A Next.js **web app** (`web-app/`) that exposes the customer-facing ordering UI and talks to the machine via `@viamrobotics/sdk`. Packaged as its own Viam module via `web-app-module`.
- A **CLI** (`cmd/cli/`) for reading a machine's brew history off the data page — `make orders` and `make fetch-order` — and for replaying recorded orders on new code (`make replay`, `replay-add`, and the `make replay-test` corpus in `coffee/testdata/replays/`), documented in the README's Development section.

Each model lives in its own package. The coffee service is `coffee/` (`package coffee`), whose files split by concern:

| Concern | Files |
| --- | --- |
| Lifecycle and command API | `module.go`, `config.go`, `api.go` (DoCommand dispatch, `Status`), `operator.go` (proceed, clear_queue, reset_world, cancel, cancel_order), `actions.go` (`execute_action` and its options: `with_glass`, `plan_only`, `ice_dwell_sec`), `plan_only.go` (`dryRun`: what a `plan_only` action records instead of moving), `cup_flow.go` (`run_cup_flow`), `pause_file.go` (the queue pause kept on disk, so it survives reconfigures and reboots; unreadable means paused), `issues.go` (`report_issue`: a customer's report on an order, by `order_id`, pushed to the `order-issue-sensor` named by `issue_sensor_name`) |
| Order record and replay | `recording.go` (`OrderRecording`: with `save_motion_requests_dir` set, the pose switches, vision services, gripper and frame system service are wrapped so each order saves what it read from the cell next to its plans), `replay.go` (`Replay`: rebuilds the service from fakes answering from a recording and runs the order on the current code; `skipWaits` makes every wait that goes through `s.after` return at once, so new timed waits in the order path must use `s.after`/`s.sleepCtx`, not `time.After`/`time.Sleep`) |
| Brew cycle | `prepare.go` (`prepareDrink` and its fault pause), `prepare_mug.go` (`prepareHotWater`, the phases of hot water and hot chocolate, and the Americano's top-up serve), `steps.go` (`Step`, `runSteps`/`executeStep`, step labels and `setStep`), `brew_steps.go`, `poses.go` (pose and frame names, startup pose validation), `order_intake.go`, `queue.go` |
| Serving and drink variants | `serving.go`, `serving_slots.go`, `slot_displays.go` (`serving_slot_displays`: one character LCD per serving slot showing the customer and drink until it is cleared 10 minutes later), `iced.go`, `ice_station.go` (the COSTWAY ice maker: the glass set down on its tray, the flap pulled open for the dwell, the glass picked back up — the `ice_*` actions, planned as two sequences; hardware in `hardware/costway-ice/`), `milk.go`, `spice.go`, `door.go`, `hot_water.go` (the arm turns the hot water dial through the printed lever in `hardware/hot-water-knob/`), `mug.go` (`mugStation`: the spots the mug is set down at and regrabbed from — the hot water spout and the chocolate dispenser — and the mug's slide from the group head to the spout), `chocolate.go` (the chocolate dispenser's lateral lever, swept in a horizontal arc to alternate sides, its side kept in a `persistedUint` like the next serving slot), `vessel.go` (`vessel`: what differs between a cup and a mug under the group head, and the vessel versions of approaching, grasping and backing out with the brewed cup or mug) |
| Motion planning | `motion.go`, `arm_run.go` (`armRun`: one lease holder's use of the arm — an order plans ahead, handing moves with their gripper actions, gripper checks and waits to an execution goroutine and settling at stopping points; every other run executes each move as it is handed off), `chunk.go` (every motion of a run goes through `addMotion` and is planned with `armplanning.PlanMotionSequence`: `inChunk` records a stretch of moves and plans its motions together (nested `inChunk` calls join the outer chunk), and a motion outside one is planned as a chunk of its own; `allOrNothing` marks a stretch inside a chunk that must never run in part (the ice flap pull): nothing flushes while it records, and a failure drops what it recorded; an order hands the planned moves to its execution goroutine, any other run runs them as the chunk flushes), `placement.go` (where the frames will stand for a scene edit or a pivot's start: inside a chunk, the frames on the arm are placed by the last recorded motion's goal; only what needs the arm's joints flushes the chunk), `motion_requests.go` (each motion kind built as a plan request from given frame-system inputs), `scene.go` (`sceneState`: the frame system, where the arm stands and the held-item, filter-lock, staged-glass, staged-mug, milk, fridge-door, hot-water-lever and ice-flap facts; a published scene is never changed — `editScene` publishes an edited copy, and each run tracks the scene it has planned and the one its executed moves left), `held_geometry.go`, `collisions.go`, `joints.go` (`input_range_override`), `glass_relative_poses.go` (pour poses resolved against the staged glass), `handle_relative_pose.go` (the filter release and re-grab resolved against the locked portafilter handle) |
| Pickup | `grab.go` (`reachAndGrab`: the planned approach, slow grab and verify shared by every pickup; `areaShieldCollisions`; `sayAndWaitForRetry`), `cup_pickup.go` (vision pickup of cups and glasses), `mug_rack.go` (mugs taken off the wall rack's hooks set by `mug_rack`, the next hook kept in a `persistedUint`; `cycle_mugs`), `gripper_state.go`, `detection_snapshot.go` |
| Peripheral integrations | `slack_notify.go`, `daily_summary.go`, `sensor_usage.go`, `delivery.go` (cart heartbeat, dock, and handover), `delivery_slots.go` (placing a delivery drink directly in the docked cart's AprilTag-marked slots), `keepalive.go` (purge loop), `keepalive_config.go` (`KeepAlive` and its window) |
| Order model (`coffee/order/`, `package order`) | `order.go` (`Order`), `queue.go` (`Queue`), `request.go` (`prepare_order` decoding), `drinks.go` (drink catalog and `Menu`), `reading.go` (`Reading` for the order sensor), `issue.go` (customer issue catalog, `report_issue` decoding, `IssueReport`) |
| Speech (`coffee/speech/`, `package speech`) | `phrases.go` (spoken line tables and pickers), `speaker.go` (`Speaker`, `say_async` to the speech service), `fault_alarm.go` (`FaultAlarm`, the `fault_active` flag and failure line) |
| Slack reports (`coffee/report/`, `package report`) | `notifier.go` (`Notifier`, the one Slack send path), `failure.go` (failed-order alert), `daily_summary.go` (order digest), `links.go` (app.viam.com deep-links) |
| Camera clips (`coffee/clips/`, `package clips`) | `saver.go` (`Saver`: per-order clip saves through the video-store multiplexer, pending-clip records, and the `cleanup_pending_clips` recovery sweep) |
| Spatial math (`coffee/geom/`, `package geom`) | `pickup.go` (`Candidate`, centroid merge/rank and the per-centroid container box (`ContainerCandidates`), `PoseRelativeTo`, `CameraToWorldPose`, `ContainerBox`, `MugGeometries`), `rack.go` (`RackGrabs`, `UnhookRetreat`), `shelf.go` (`ShelfTileCenters`, `SlotIndex`), `surface.go` (`SurfaceBox`, `WorldAnchoredSurfaceBoxes`, `SurfaceTopZUnder`); pure functions with no service state, called from `cup_pickup.go`, `mug_rack.go`, `serving_slots.go`, `serving.go`, `held_geometry.go`, `glass_relative_poses.go` and `door.go` |

`coffee/order`, `coffee/speech`, `coffee/report`, `coffee/clips`, and `coffee/geom` depend on nothing in `coffee`, so they must never import it. The other models are sibling packages: `ordersensor/`, `orderissuesensor/`, `maintenancesensor/`, `customerdetector/`, `crm/`, `chorewheel/`, `refilldisplay/`, `multiposesexecutionswitch/`. `crm/` (`viam:beanjamin:crm`) holds customer profiles keyed by email — today the loyalty ledger (`ledger.go`: points credited per completed drink, pooled toward configured rewards) and its DoCommands (`crm.go`, plus `recap.go` for the Slack rewards recap); the coffee service only calls its `credit_points`, through `crm_name` (`creditLoyaltyPoint` in `coffee/queue.go`). `chorewheel/` (`viam:beanjamin:chore-wheel`) posts the weekly maintenance rota to Slack through `report.Notifier`; it is independent of the coffee service (`wheel.go` is the rotation and message, `chorewheel.go` the service). `refilldisplay/` (`viam:beanjamin:refill-display`) keeps the stream deck's Refill page live: it reads a `sensor-monitor`, works out each button's text and color, and updates the keys by name with `update_display`; pressing a key sends it `refill`, which resets that counter on the usage sensor. It is independent of the coffee service. There is no top-level Go package; `cmd/module/main.go` registers every model.

## Common commands

Go module (run from repo root):

```bash
make                  # build bin/beanjamin (default target)
make test             # go test ./...
make lint             # gofmt -s -w . && golangci-lint run
make module.tar.gz    # package for Viam (use `make module` to run tests first)
make setup            # install nlopt (brew on macOS, apt on Linux) + go mod download
```

Run a single Go test:

```bash
go test ./... -run TestName
go test ./coffee -run TestEnqueueOrder   # coffee package
go test ./customerdetector -run TestFoo  # subpackage
```

Web app (run from `web-app/`):

```bash
npm ci                # install (matches Makefile's web-app-install)
npm run dev           # next dev
npm run build         # next build (static export into web-app/out)
npm run lint          # eslint
```

Build the bundled web-app Viam module from repo root: `make web-app-module` (runs `npm run build` + builds `cmd/web-app` Go launcher).

## Architecture

### Coffee service lifecycle

`prepareDrink` in `coffee/prepare.go` is the core orchestrator. An order flows:

1. `DoCommand{"prepare_order": ...}` enqueues an `order.Order` into the `order.Queue` (`coffee/order/queue.go`); `enqueueOrder` in `coffee/order_intake.go` validates it.
2. A background queue consumer (`beanjaminCoffee.processQueue`, `coffee/queue.go`) pops one order at a time and invokes `prepareDrink`.
3. `prepareDrink` advances through 9 phases, each run by its `runPhase` closure, which publishes the step label (visible through `get_queue` and the order sensor) and opens a trace span. Hot water and hot chocolate brew no coffee, so `prepareDrink` hands them to `prepareHotWater` (`coffee/prepare_mug.go`), which runs their own 8 or 9 phases through the same `runPhase`. The phases are small methods (`grindCoffee`, `tampGround`, `brew`, `cleanPortafilter`, etc. in `coffee/brew_steps.go`) that each execute a list of `Step` structs through `executeStep` (`coffee/steps.go`), which drives the motion layer in `coffee/motion.go`.
4. On completion/failure, the order is moved to `recent` for `order.RecentDisplayDuration` (15s) so the UI can render "Ready!" without diffing polls.
5. A single reading per attempt is pushed to the optional order-sensor sink (`ordersensor/`, discovered from deps through the `orderSensorSink` interface in `coffee/queue.go`), and an async clip save is requested on the optional `cam_storage_mux_name` video-store multiplexer.

`cancel`, `clear_queue`, and `proceed` (`coffee/operator.go`) manipulate the same state. Only one routine runs at a time: `s.lease` (`armLease` in `coffee/arm_lease.go`) keeps the holder's name, the pause and the shared `cancelCtx` under one `mu`. Whatever changes the pause then calls `savePause`, which copies it to disk (`coffee/pause_file.go`); `NewCoffee` starts from the saved one. Troubleshooting commands take the arm with `claimManual`, which ignores the pause; the order queue (before it starts each order) and the keepalive purge use `claimAutomated`, which is refused while paused. Everything that moves the arm or gripper claims through `s.claimArm` (`arm_lease.go`), which wraps those two and also refuses while the settled scene has the claws holding the ice flap open; only `proceed` and `reset_world`, which clear that, claim the lease directly. A claim hands back `cancelCtx` in the same step so cancellation can interrupt motion; `release` gives the arm back. Every claim opens an arm run (`startRun`/`startDirectRun`, `coffee/arm_run.go`) that starts from the settled scene and settles its executed scene back when it ends; between runs only `settledScene` exists.

### Motion layer

`coffee/motion.go` wraps Viam's motion-planning APIs. Poses are resolved through `multi-poses-execution-switch` components (one for the filter, one for the claws, configured via `pose_switcher_name` / `claws_pose_switcher_name`). Each `Step` declares a pose name, optional linear constraint, optional circular motion (used for grinding/cleaning), and optional allowed collisions for contact phases.

Every motion is built as a request in `coffee/motion_requests.go`, then planned on its own by `planMotion` (which also persists the request/response pair and tags planning failures with `errMotionPlanning`) and, for the paths that execute straight away (outside a run, or in a sync region), `planTrajectory` — or, in a run, by `planChunk` (`coffee/chunk.go`), together with the rest of its chunk, which saves and tags its requests the same way. Put anything that must apply to all five motion kinds — direct move, pivot, circular, arc, no-spill carry — in the request builders or in both planners rather than in the individual callers. `save_motion_requests_dir`, if set, dumps motion-request JSON per plan for offline debugging.

### Config pattern

All models follow the standard Viam `Validate`/`newX` pattern — see `coffee/config.go` for the coffee service's `Config`, and the sibling model packages (e.g. `maintenancesensor/`) for simpler examples. When adding a new tunable, follow the `BrewTimeSec` / `GrindTimeSec` pattern: add a `float64` field with `omitempty`, add a small helper on `beanjaminCoffee` that returns the configured value or a default constant defined near the feature's code.

### Web app

`web-app/app/page.tsx` is a thin view selector: it renders the **fleet dashboard** (`web-app/app/dashboard.tsx`, with `web-app/app/home/` components — a machine list with a per-machine status dot and queue summary, per-machine reliability cards (mean drinks between failures, computed in `home/reliability.ts`) with a table of customer-reported issues (`home/issues-table.tsx`, read from the `order-issues` component and joined to `order-events` by order ID), order charts, and leaderboards) or the single-machine **kiosk** (`web-app/app/kiosk.tsx`, with `web-app/app/order/` components — `welcome` → `drink` → `name` → `face-register` → `confirmation`, with a right-rail `order-tracker`; `welcome` also leads to `report-issue`, where a customer picks one of the machine's recent orders (the one being made plus finished ones read from tabular data) and reports a problem with it,, to `refills`, which shows the `refill-display` service's counters through its `get_counters` and marks one refilled with `refill` (the button appears only when that call succeeds), and to `profile`, where a customer reviews and deletes the face photos they are recognised by and adds more through the same `face-register` capture flow, or enrolls an email it has no photos for; a greeting on `welcome` holds until the greeted customer goes unseen for `clearAfterSec` (`order/greeting.ts`) and carries a "Not {name}?" link that keeps that match from being greeted again while the same person stays (`order/dismissals.ts`) and leads to `not-me`, which offers `profile` to teach the machine their face) based on the `?view=` query param (`?view=machine` selects the kiosk; `?view=rewards` selects `web-app/app/rewards.tsx`, the loyalty page, which reads the viewer's email from their Viam access token and sends it to the `crm` service). Everything is served from one static entrypoint, so the kiosk can't have its own route — a refresh on a nested path would 404. `web-app/app/lib/viamClient.ts` wraps the Viam TS SDK and is where `DoCommand`s are issued against the coffee and customer-detector services. Connection lifecycle helpers live in `web-app/app/lib/connectionManager.ts`: `withTimeout`/`disconnectQuietly` (the dial-timeout and teardown primitives) plus `createConnectionManager`, a per-machine connection pool with in-flight dedup that the dashboard uses (one pooled connection per machine). `useViamConnection.ts` is the kiosk's single connection — it dials directly with those shared helpers and runs a heartbeat, without the pool. The tracker polls `get_queue` to render step state and ready-to-pick-up cards; the dashboard polls each machine and colors its status dot green (coffee service answering), yellow (reachable but coffee service absent), or gray (offline). Below the chart, `home/orders-panel.tsx` renders one `Panel` at a time — today's orders across every machine (open by default), one machine-day picked off the chart, or the last 7 days of errors — each row expanding to its camera clips, which are matched to the order by data tag plus a `video/mp4` mime filter (the order ID also tags every saved motion-plan JSON).

## Lint and style

`.golangci.yml` disables several staticcheck rules — most notably `ST1005` (capitalized errors are fine, e.g. "Google") and `ST1003` (snake_case identifiers are tolerated). Always run `make lint` before committing Go changes; it runs `gofmt -s -w .` in place.

## Conventions

- **Pose work**: when iterating on arm poses, use `viam robot part motion get-pose` / `set-pose` against a running machine (see the README "Development" section) rather than guessing coordinates; commit new poses into the `multi-poses-execution-switch` config only after verifying them physically.
- **Ordered steps carry labels**: the `step N/9: ...` (`step N/8` or `N/9` in `prepareHotWater`) progress lines are derived from the phase tables `drinkPhases` / `hotWaterPhases` / `hotChocolatePhases` in `coffee/steps.go`; when adding, removing or reordering a phase in `prepareDrink` or `prepareHotWater`, edit the table rather than writing numbers by hand. The `setStep` label surfaces to the UI and the tracker collapses/expands based on it.
- **Config docs live in `README.md`**: when you add or rename a `Config` field, update the corresponding model section in `README.md` so operators have an accurate reference.
