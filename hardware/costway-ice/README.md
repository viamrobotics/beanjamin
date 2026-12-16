# COSTWAY ice maker

Cappuccina's ice comes from a COSTWAY countertop ice maker, the same model the
Cocktails robot uses ([`viam-labs/cocktail-bot`](https://github.com/viam-labs/cocktail-bot),
`bartender/dispense.go`, `dispenseIce`). It has no remote control: the arm works it.

## How it pours

Ice falls only while the dark flap at the top of the front panel is pulled
open; it stops the moment the flap closes. The round ON/OFF button below the
flap is not the trigger. So the claws hold the flap open for the whole dwell
(`ice_dwell_sec`, default 5 s), and anything that stops the arm while it holds
the flap (a cancel, an e-stop, a fault) leaves ice pouring until someone lifts
the claws off. The coffee service records the flap as held open for that
stretch and lists it in a fault's stranded state; `proceed` and `reset_world`
forget it (`ice_flap_cleared: true` in their response).

The glass stands on the drip tray under the steel section's ~60 mm overhang:
~180-190 mm from the tray to the steel's underside, so a 165 mm glass clears it
by ~20 mm.

## Obstacles (on Cappuccina's machine config)

All relative to one base frame, `ice-maker`, at world (-507, -600, 0): the
bottom centre of the black base's front face, facing +y (toward the arm).

| Obstacle | What it is |
| --- | --- |
| `ice-maker` | the body, a 280 x 280 x 430 box behind the frame's origin |
| `ice-maker-top` | the steel section overhanging the tray (y -540..-600, z 230..430) |
| `ice-maker-platform` | the drip tray (y -405..-600, top at z ~30, confirmed by the taught deposit pose) |
| `ice-maker-lever` | the flap's swept volume: 80 x 60 x 80 at world (-509, -510, 364), the flap (z ~330-398) plus 60 mm of swing in front of the face |

The claws may touch `ice-maker-lever` on the moves onto, along and off the
flap; the held glass may touch `ice-maker-platform` going down onto the tray
and coming back up off it. `clean-cup-area-shield` (the slanted box over the cup
rack) reaches the tray's front-left corner: the claws come in yawed ~25° to clear
it, and pass ~1.5 mm from it, so every move in and out of the tray runs along the
claws, never sideways.

## Poses (claws-position-switch, `grip-point`, world frame)

| Pose | Value on Cappuccina | |
| --- | --- | --- |
| `ice_lever_engage` | (-509.0, -505.6, 385.5), o (0.0005, -0.8205, -0.5716), θ -89.7 | claws **closed**, rolled to θ ≈ -90 so the prongs stack top and bottom, tilted ~35° down; the notch between the prongs hooks the flap's top edge |
| `ice_lever_hover` | `ice_lever_engage` + z 129.4 | straight above the engage, so the hook comes straight down onto the edge |
| `ice_lever_pulled` | (-509.2, -496.2, 357.3), same orientation | ~9 mm toward the arm and ~28 mm down: the flap held open |
| `ice_deposit_place` | (-506.8, -570.9, 120.0), o (-0.4208, -0.9071, 0.0009), θ 0 | the glass on the tray, claws level and yawed toward the arm's side, glass base ~5-7 mm above the tray and ~5 mm off the body |
| `ice_deposit_approach` | `ice_deposit_place` backed 100 mm along the claws | where every move into and out of the tray starts and ends |

The glass poses were taught with the glass held at mid-height, as an order grips
it (the held glass is modelled centred on the grip point; a glass held lower
gives poses 15-25 mm too low).

## The routine

`dispense_ice` in `coffee/ice_station.go` (README: **Ice maker**): set the glass
down, close the claws, pull the flap for the dwell, let it go, pick the glass
back up. `ice_place_glass`, `ice_pull_flap` and `ice_regrab_glass` run the
parts on their own; every one of them takes `plan_only: true`.

The arm must stay on the ice maker's side of its base: both base angles a full
turn apart reach the station, and the other one swings the arm over its
shoulder, after which the pull can't be planned at all. Every ice move is
planned with the base in `ice_station_base_joint_range_degs` (-230..-60 on
Cappuccina; the station sits at J1 ≈ -150) and the other joints on the near
side of a full turn, and a planned move that turns a joint too far is refused
before anything moves.

## Teaching the poses: `icejog`

`icejog/` is a guided jog-and-save tool for the five poses. It gates on a prep
checklist (queue paused with `{"cancel": true}`, portafilter out of the claws,
arm home, a hand on the e-stop), then walks the poses in teaching order (claws
empty first: hover, engage, pulled; then the glass in the claws: place,
approach), saving each one to `ice-poses.json` in the switch's pose format with
`ok`; a restart resumes at the first unsaved pose.

```bash
VIAM_API_KEY=<key> VIAM_API_KEY_ID=<key-id> go run ./hardware/costway-ice/icejog
```

Every jog is planned by the motion service (straight lines of at most 30 mm,
rotations of at most 15° about world axes, `to X Y Z` / `go NAME` hops of at
most 150 mm after a confirmation), checked (the base may turn at most 30°, no
joint more than 90°) and then exactly that plan is executed. The claws may touch
only `ice-maker-lever`; the portafilter the model still shows in the claws is
ignored. A glass in the claws is modelled only after `glass on`. Long free
moves with an unmodelled glass are what these checks are for: one swung the base
160° and J4 ~500°, hit the glass into the arm's base, faulted servo 4 and
tripped the e-stop.
