# blender-mcp

**Ask for a 3D scene, and watch your AI agent build it in Blender.**

<table>
  <tr>
    <td width="50%"><a href="https://cdn.jsdelivr.net/gh/17twenty/blender-mcp@media/lamp.mp4"><img src="docs/images/lamp.jpg" alt="Render of a green and brass desk lamp. Links to the video."></a></td>
    <td width="50%"><a href="https://cdn.jsdelivr.net/gh/17twenty/blender-mcp@media/camera.mp4"><img src="docs/images/camera.jpg" alt="Render of a red vintage camera with its lens off, on a marble plinth. Links to the video."></a></td>
  </tr>
  <tr>
    <td valign="top"><b>Built from nothing.</b> A desk lamp, modelled, given materials, rigged so its joints bend, lit and rendered. <a href="https://cdn.jsdelivr.net/gh/17twenty/blender-mcp@media/lamp.mp4">Watch (1:38)</a></td>
    <td valign="top"><b>Built from an asset.</b> A <a href="https://polyhaven.com/a/Camera_01">Poly Haven camera</a>, repainted, its strap draped with cloth physics and its lens rigged to unscrew. <a href="https://cdn.jsdelivr.net/gh/17twenty/blender-mcp@media/camera.mp4">Watch (1:03)</a></td>
  </tr>
</table>

Both were recorded live in Blender by an agent using this server, then cut and
sped up in places.

blender-mcp is an [MCP](https://modelcontextprotocol.io) server, so it works
with Claude Code, Klaudia and other MCP clients. The agent can:

- **Build:** modelling, modifiers, materials, cameras, lights, physics,
  rigging and animation.
- **Look:** it takes viewport captures and renders, sees what it made, and
  fixes what's wrong.
- **Hand over:** it checks meshes for problems and exports for Godot and other
  engines.

You can watch it work in your own Blender and undo any step with Ctrl-Z. It's
one program with nothing else to install but Blender itself:
**[get started](#install)**.

It was inspired by [ricky-yosh/blender-mcp](https://github.com/ricky-yosh/blender-mcp),
a Python server for Blender → Godot game development. This one was rebuilt
from the ground up in Go and extended well beyond it, and it keeps the Godot
focus: glTF export tuned for Godot, and custom properties as Godot metadata.
Thanks to the original for the idea.

## What's different

|                         | original (Python)                   | this (Go)                                                |
|-------------------------|-------------------------------------|----------------------------------------------------------|
| server                  | FastMCP in a pipx venv              | one static binary, no runtime                            |
| Blender side            | add-on holding every tool's code    | a small fixed shim; every tool is Go                     |
| connection              | new TCP connection per call         | one persistent, multiplexed connection                   |
| long renders/exports    | fail at a fixed 30 s timeout        | no timeout; progress notifications                       |
| several agent sessions  | -                                   | any number of clients at once                            |
| no Blender open         | fails                               | starts a headless Blender itself                         |
| seeing the scene        | -                                   | viewport capture and renders as images (≤ 2000 px)       |
| tools                   | 21                                  | 102, in groups you can switch on and off, plus 2 opt-in Poly Haven tools |
| undo                    | -                                   | each tool call is one Ctrl-Z in the GUI                  |
| install                 | copy a file, enable by hand         | `blender-mcp install`                                    |
| glTF export on Blender 4.2+ | fails (`export_colors` was removed) | works                                                |
| custom properties in the GLB | dropped (`export_extras` never set) | exported as glTF extras, which Godot reads as metadata |

### Coming from the original

Its calls work unchanged, checked by `TestParityWithOriginal`, which replays
all 21 of its tools against Blender:
- its `{"params": {...}}` argument shape;
- its defaults (`create_object` makes a cube when no type is given) and its
  value ranges (PBR values 0–1, fps 1–240);
- `blender_check_connection`, which answers from `blender_status` and adds
  `connected`.

Most tools take more than they did; for example `set_transform` also takes
`rotation` in degrees.

What does differ:
- **Port 9878**, not 9877 (`BLENDER_MCP_PORT`), so both can run side by side
  while you move over. An old client config pointing at 9877 reaches
  nothing.
- **`execute_python` returns `{stdout, result}`** with `result` as JSON. The
  original returned `{executed, output}`, with `output` being `str(_result)`.
  Those keys are deliberately not added: `output` would repeat the result as
  a string, doubling large results, and a failure is a tool error carrying
  the traceback of your code and what it printed, so `executed` says
  nothing. Results come back whole, at any depth; NaN and infinity come back
  as strings; `exit()` stops the script, not Blender; there is no time
  limit. A tool result over 4 MB is refused with advice instead of being cut
  or breaking the client.
- **A token** guards the connection, so another local process can't drive
  your Blender.

### Compared with ahujasid/mcp-for-blender

[ahujasid/mcp-for-blender](https://github.com/ahujasid/mcp-for-blender) is
the most widely used Blender MCP (surveyed at version 2.7.1, December 2026).
What it has, and where this server stands:

| | ahujasid | this |
|---|---|---|
| Raw Python | prints only | prints, `_result` as JSON, traceback on error |
| Seeing the scene | `look` (views, frames) | `viewport_capture`, `render`, `contact_sheet` (views, frames) |
| API lookup | – | `api_docs`, from the running Blender |
| Poly Haven search and import | yes | yes (opt-in `assets` group) |
| Sketchfab, Poly Pizza | yes | no |
| Texture onto an object | replaces all its material slots; needs existing UVs | `polyhaven_import apply_to` replaces one slot and unwraps if needed |
| AI generation (Tripo, Hunyuan3D, Rodin, Meshy), cloud rendering | yes, paid third-party services | no, by choice: each needs an account and a key |
| Telemetry | on by default | none |
| Remote Blender | yes, unauthenticated | loopback only |
| Modelling, materials, rigging, checks, export | through raw Python | about 80 dedicated tools |

### Compared with Blender's own MCP server

Blender Lab publishes an [official MCP server](https://www.blender.org/lab/mcp-server/).
It describes itself as a lightweight, natural language interface to Blender's
Python API, for getting at the documentation and for exploring and
understanding complex setups. This one is for building: modelling, rigging,
checking and exporting assets.

| | Blender Lab (as documented, January 2027) | this |
|---|---|---|
| How the agent makes changes | writes Python, which runs in Blender | 102 tools, most for a specific job; `execute_python` covers the rest |
| Its documented examples | analysing a scene, finding and fixing problems, renaming data-blocks, documenting node setups | [building a lamp from nothing, and reworking an asset](#blender-mcp) |
| Guards | none on generated code; its docs recommend a virtual machine, or a system without sensitive data | a [token](#security) on the connection; raw Python can be switched off; a read-only mode |
| Install | an add-on, plus an `.mcpb` bundle or a source install | one binary, then `blender-mcp install` |
| Blender | 5.1 or newer | 5.3 or newer |

Raw Python can do nearly anything Blender can, so this isn't about what is
possible. Dedicated tools save the agent from writing a script for each step,
and they still work with raw Python switched off. With it on, which is the
default, this server runs generated code too, so the same care applies. To
question, document or script a scene with something from the Blender project
itself, use theirs.

### Why there is still some Python

Blender's API (`bpy`) exists only inside Blender's embedded Python
interpreter; Blender has no C or Go API for add-ons. So one Python file has
to run inside Blender. Here it is a **generic shim**
(`internal/addon/blender_mcp.py`, embedded in the binary): a socket, a queue
onto Blender's main thread, and eight data-level step kinds (get, list, set,
call, operator, array and nested for bulk geometry reads, exec). It doesn't
know what a tool is. Every tool is written in Go as a batch of those steps,
and the deciding, filtering, counting and geometry maths happen in Go over
the data they return; a test fails the build if Python logic creeps into a
Go string. Adding a tool never touches the Python.

## Install

You need the latest [Blender](https://www.blender.org/download/) (5.3 or later). Quit it
before you start.

**1. Download** the file for your computer:

| computer | download |
|---|---|
| Mac, Apple silicon (M1 or later) | [`blender-mcp_darwin_arm64.tar.gz`](https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_darwin_arm64.tar.gz) |
| Mac, Intel | [`blender-mcp_darwin_amd64.tar.gz`](https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_darwin_amd64.tar.gz) |
| Linux, x86-64 | [`blender-mcp_linux_amd64.tar.gz`](https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_linux_amd64.tar.gz) |
| Linux, ARM | [`blender-mcp_linux_arm64.tar.gz`](https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_linux_arm64.tar.gz) |
| Windows | [`blender-mcp_windows_amd64.zip`](https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_windows_amd64.zip) |

**2. Put** the `blender-mcp` program from it in `~/.local/bin` (Mac, Linux) or
`%LOCALAPPDATA%\blender-mcp` (Windows).

**3. Run** `blender-mcp install`. It writes the add-on into Blender and
enables it.

When you upgrade, run `blender-mcp install` again, then `blender-mcp reload`
while Blender is open. That loads the new add-on into the running Blender, so
you don't have to restart it and lose your session. Add-ons older than
protocol 6 can't reload, so restart Blender once after the first upgrade.

These commands do all three steps. On Mac and Linux, change `darwin_arm64` to
match the table:

```sh
mkdir -p ~/.local/bin
curl -fL https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_darwin_arm64.tar.gz | tar -xz -C ~/.local/bin blender-mcp
~/.local/bin/blender-mcp install
```

On Windows, in PowerShell (change `BLENDER_PATH` if Blender is elsewhere):

```powershell
$dir = "$env:LOCALAPPDATA\blender-mcp"
Invoke-WebRequest https://github.com/17twenty/blender-mcp/releases/latest/download/blender-mcp_windows_amd64.zip -OutFile "$env:TEMP\blender-mcp.zip"
Expand-Archive "$env:TEMP\blender-mcp.zip" $dir -Force
$env:BLENDER_PATH = "C:\Program Files\Blender Foundation\Blender 5.3\blender.exe"
& "$dir\blender-mcp.exe" install
```

**4. Connect your agent.** For Claude Code on Mac or Linux:

```sh
claude mcp add --scope user blender -- ~/.local/bin/blender-mcp
```

On Windows:

```powershell
claude mcp add --scope user blender -- "$dir\blender-mcp.exe"
```

For [Klaudia](https://github.com/greenthread-ai/klaudia), add `blender` to
`~/.klaudia/.mcp.json`, which covers every project (create the file if it
isn't there; if it is, add the entry alongside your other servers). Use the
full path, with your own user name:

```json
{
  "mcpServers": {
    "blender": { "command": "/Users/you/.local/bin/blender-mcp" }
  }
}
```

To have it in one project only, put the same thing in that project's
`.klaudia/.mcp.json`. Then start Klaudia, or run `/mcp` in a session that is
already open to reconnect. If a long render times out, set `"timeout"` (in
seconds) on the `blender` entry.

Settings go in the entry's `env`. For example, to add the Poly Haven tools
(off by default, since they reach a third-party service):

```json
{
  "mcpServers": {
    "blender": {
      "command": "/Users/you/.local/bin/blender-mcp",
      "env": { "BLENDER_MCP_TOOLS": "all,assets" }
    }
  }
}
```

The other settings are under [Configuration](#configuration).

Other clients are under [Use it from an agent](#use-it-from-an-agent).

**5. Check it.** Open Blender, start your agent, and ask it to call
`blender_status`. It should report `"background": false`.

- **macOS says it can't verify the program:** this happens when a browser
  downloaded it. Run `xattr -d com.apple.quarantine ~/.local/bin/blender-mcp`.
- **`Blender not found`:** set `BLENDER_PATH` to the Blender executable.

With Go installed, `go install github.com/17twenty/blender-mcp/cmd/blender-mcp@latest`
replaces steps 1 and 2.

`install` finds Blender in its usual place (or `$BLENDER_PATH`), asks it where
its add-ons go, writes the shim there and enables it in your preferences,
keeping the rest of your preferences intact.

## Use it from an agent

Add it to your MCP client. For Klaudia (`~/.klaudia/.mcp.json`) or
Claude Code (`.mcp.json`):

```json
{
  "mcpServers": {
    "blender": { "command": "blender-mcp" }
  }
}
```

Use the absolute path (e.g. `~/go/bin/blender-mcp`) if your client does not
inherit a `PATH` that includes it.

### Live modelling run

1. **Open Blender** normally. With the add-on enabled, it starts listening
   on `127.0.0.1:9878` straight away. The **MCP** tab in the 3D view's sidebar
   (`N`) shows it, with a Start/Stop button.
2. **Start your agent** (or reconnect the server, e.g. `/mcp` in Klaudia).
3. Ask it to call `blender_status`. It should report `"background": false`.
   That means it is driving the Blender in front of you, and everything it
   does appears live.
4. Ask for something: *"Model a low-poly treasure chest, give it wood and
   brass materials, light it, and show me a render."* The agent looks at
   its work with `blender_viewport_capture` as it goes.
5. Anything it did can be undone with Ctrl-Z, one tool call at a time.

With no Blender open, the server starts a headless one in the background
on first use. The modelling tools work the same; captures become quick
Workbench renders through the scene camera.

### Configuration

| variable           | default | meaning                                                              |
|--------------------|---------|----------------------------------------------------------------------|
| `BLENDER_MCP_MODE` | `auto`  | `auto`: a running Blender, else headless. `live`: never start one. `headless`: always start its own. |
| `BLENDER_MCP_PORT` | `9878`  | the GUI add-on's port (set it for both Blender and the server)       |
| `BLENDER_PATH`     | found   | the Blender executable                                               |
| `BLENDER_MCP_FILE` |         | a `.blend` a headless Blender opens                                  |
| `BLENDER_MCP_PYTHON` | `on`  | `off`: no `execute_python`, plain data paths only (see Security)     |
| `BLENDER_MCP_READ_ONLY` | `0` | `1`: only tools that do not change the scene or disk                 |
| `BLENDER_MCP_TOOLS` | `all` | `core`, or a comma list of groups: `scene`, `objects`, `mesh`, `modifiers`, `materials`, `nodes`, `camera`, `animation`, `io`, `capture`, `physics`, `shapes`, `checks`, `rigging`, `reference`, `generic`; `assets` (Poly Haven) only when named |

Clients that send every tool's schema with every request pay for all of
them: about 62 KB (roughly 15k tokens) for all tools, and about 30 KB for
`core` (scene, objects, materials, camera, io, capture, generic). Clients that load tools on demand, such as
Klaudia's tool search, pay neither up front.

## Tools

- **Scene & file**: `status` (and `check_connection`, the original's name for it), `get_scene_info`,
  `list_objects`, `new_file`, `open_file`, `save_file`, `set_frame`, `set_render_settings`
  (engine, Cycles `device` CPU or GPU, resolution, samples; its `cycles_device` says which device
  Cycles will actually render on, and whether a GPU enabled in Preferences is going unused; device
  GPU with no GPU ticked in Preferences renders on the CPU with no warning, and it says so)
- **Objects**: `create_object` (14 primitives, empties, text, curves),
  `create_mesh` (from vertices/faces), `get_object_info`, `delete_object`,
  `duplicate_object`, `set_transform`, `set_name`, `set_parent`, `select_objects`,
  `join_objects`, `apply_transform`, `set_origin`, `shade`, `set_visibility`,
  `create_collection`, `move_to_collection`
- **Mesh**: `edit_mesh` (any `mesh.*` operator in edit mode), `uv_unwrap`, `boolean`,
  `loft` (skin cross-sections into torsos, limbs and hulls; superellipse or point rings),
  `hair_strands` (grow a mesh groom of tapered ribbon strands on a skull ellipsoid: hairline,
  parting, gravity, clumping, frizz and body colliders, a hemline cut, shorter front and side
  lengths for face-framing strands, and part cover that leaves a visible parting, with
  root-to-tip attributes and a HairUV map for shading; `shading: {}` also builds and assigns a
  hair material: anisotropic highlights along the strands, per-strand colour and roughness
  variation, roots darker than tips (`root_value` 0.7 / `tip_value` 1.1, measured in a Cycles
  render); EEVEE, which has no anisotropy, gets its own output with a dimmer, less specular copy
  so it renders the same brown as Cycles instead of a lighter grey sheen, tunable per scene with
  `eevee_value` (brightness, 0-2, default 0.8) and `eevee_specular` (0-1, default 0.3); Cycles
  ignores both),
  `soft_deform` (proportional edits: move,
  scale, rotate or smooth the vertices in a soft region, mirrored if asked, to sculpt existing geometry;
  `rotate: {axis, angle}` (world-space axis, degrees) turns each vertex about `pivot` (default the
  region's center) by the angle times its falloff weight, so it keeps its distance to the pivot (a
  lid over an eyeball, a jaw about its hinge, a curling finger); in one op it applies before `scale`
  and `offset`, and `mirror_x` mirrors it (pivot x and axis y, z flip);
  `smooth` (0-1, with `iterations`, default 20) evens out the curvature by default, so a hard step
  such as a wrist turns into a ramp without thinning the limb, or `smooth_method: LAPLACIAN`
  averages positions, which also shrinks; vertices outside every region are left untouched),
  `shape_key` (blend shapes for blinks, squints, visemes and pose correctives, one tool with an
  `op`: `create` adds a key, and the Basis first if there is none, from its relative key
  reshaped by the same world-space `ops` as `soft_deform` (a blink is the upper lid rotated
  about the eyeball's centre, `rotate: {axis: [1, 0, 0], angle: 40}` with `pivot` at the eye's
  centre and a SMOOTH falloff, so it stays on its shell instead of cutting into the eyeball) or from a same-topology `from_object`, with an optional
  `relative_key` and `vertex_group` mask; the edit goes into the new key only, never into Basis,
  and a new key starts at value 0. `set` changes `value`, `slider_min`/`slider_max`, `mute`,
  `relative_key` or `vertex_group`; `keyframe` keys the value over frames with an
  `interpolation` (the F-curves are on the mesh's shape-key datablock, which `animate` cannot
  reach); `list` gives every key's value and settings; `remove` deletes a key (not the Basis
  while others remain). Keys apply before modifiers, so a skinned mesh still follows its rig)
- **Modifiers**: `add_modifier`, `set_modifier`, `get_modifier`, `apply_modifier`, `remove_modifier`
- **Materials**: `create_material`, `assign_material`, `set_material_color`,
  `set_material_pbr`, `list_materials`, `add_texture` (colour, roughness, metallic, normal or
  alpha maps, with colour spaces set; meshes using the material get UVs if they have none).
  A `transmission` above 0 (glass, a cornea) also turns on the material's
  `use_raytrace_refraction`, but EEVEE and Material Preview still show only the world through it
  (a mirror ball) unless the scene has Ray Tracing on (`scene.eevee.use_raytracing`, with
  `ray_tracing_options.screen_trace_thickness` larger than the gap to what is behind, e.g. 2.0,
  when looking straight through) or a Sphere light probe sits inside the object, between its
  surface and what is behind it: `create_light_probe` with `inside` places one (below). For an
  eye's cornea use `create_material` with `eye_cornea: true` instead (Fresnel-weighted glossy over
  Transparent, the mirror on the outside only: the iris shows in EEVEE and Cycles at the same
  brightness as with no cornea; no magnification, which measures as nothing at a 0.4 mm
  cornea-iris gap but about 9% at 3 mm), since a probe there sees only the pupil straight behind it. The tool result warns about this; Cycles needs neither
- **Nodes** (materials, world, geometry nodes): `list_nodes`, `get_node`,
  `add_node`, `set_node`, `link_nodes`, `remove_node`
- **Camera, light, world**: `create_camera`, `create_light`, `look_at`, `set_world` (colour or HDRI),
  `set_camera` (lens, depth of field, focus), `add_constraint`, `remove_constraint`,
  `create_light_probe` (`SPHERE`, `PLANE` or `VOLUME`; `location`, `rotation`, `radius` = sphere
  influence, `size` = plane/volume extent, `clip_start`/`clip_end`). With `inside: "Cornea"` (and
  optionally `camera`) it places a sphere probe so EEVEE refraction shows what is behind the glass
  without scene ray tracing: it casts the view ray through the object's centre (from the camera, or
  from -Y) and puts the probe half-way between the glass's front surface and the first other
  surface behind it, with `clip_start` a tenth of that gap and an influence radius that just covers
  the object. Blender's default `clip_start` (0.8 m) would clip an eye entirely; the fitted probe
  works at cornea scale (12 mm glass, iris 3 mm behind its front). A probe at the glass's centre
  does not, when what is behind is nearer than its `clip_start` or in front of the probe
- **Physics**: `add_physics` (cloth with presets, welding and pinning; collision; rigid and soft
  bodies). Cloth goes after an Armature modifier, so a skinned garment follows the body; `pin`
  grades how firmly each vertex holds on to it, from an existing vertex `group`, the skin weights of
  `bones`, and/or `above_z`/`below_z` with a `falloff`, multiplied (a shirt: `bones` of the torso
  frees the sleeve ends, `above_z` the hem). `simulate` (runs frame by frame with progress to
  `frame_end`, by default the scene's, then bakes every cache so `render_animation` can jump to any
  frame, in any order, also after later edits or a save and reopen; or freezes the result)
- **Shapes**: `separate` (by material or loose part, e.g. for an exploded view), `create_text`
- **Checks**: `mesh_check` (duplicate vertices, non-manifold, loose, interior and zero-area faces,
  flipped normals, n-gons), `mesh_repair` (reports the check before and after),
  `check_game_ready` (triangle and texture budgets, unapplied scale, origin, UVs, materials, bone
  influences), `check_intersections` (over a frame range, how far the animated, deformed `objects`
  poke into the `against` meshes: per-frame count and depth, the worst frames with their deepest
  vertex, per-mesh totals; `sample` tests every Nth vertex, `tolerance` ignores shallow contact;
  open or non-manifold meshes, such as a head with eye sockets, get a warning and a ray-parity
  inside test, 4 of 5 rays, that holes and inward-facing faces cannot fool); every problem names the tool that fixes it
- **Animation & rigging**: `animate` (many keys in one call; with `bone` it keys a pose bone, rotation
  in degrees, switching a quaternion or axis-angle bone to XYZ Euler with its pose kept, so 0 to 360 is a full spin), `set_keyframe`,
  `list_actions`, `create_armature`, `add_bones`, `pose_bone`, `rig_mechanical` (one bone per hard-surface part at
  its pivot: doors, lids, wheels, turrets), `auto_skin` (automatic weights, unweighted-vertex
  report, weld-and-retry, influence cap for the engine), `unrig` (remove an armature but keep
  the current pose: applies its Armature modifiers, bakes the deform of meshes parented with
  parent type Armature (`applied_parent_deform`), unparents its children where they stand,
  deletes it, and reports any constraint, modifier or driver variable that still pointed at it
  or its armature data; `remove_drivers: true` also deletes the drivers with a variable on the
  rig or its data, listed under `removed_drivers`, and leaves every other driver), `hair_rig` (rig a `hair_strands` groom so it can move: clusters the
  strands into `chains` of `bones_per_chain` bones named `<prefix>_<chain>_<segment>` off
  `parent_bone`, and weights the hair to them, fully on the head below `root_weight` and blended
  between the two nearest chains, so the rest pose is unchanged; `max_blend_distance` (metres)
  fades out a second chain farther than that from the strand, so chains that part (in front of
  and beside a shoulder) do not share strands; `replace: true` rerigs, e.g. at more bones per
  chain, removing the `<prefix>_<chain>_<segment>` bones, their vertex groups and F-curves and
  the meshes' Armature modifier for this armature first (other bones, prefixes and groups are
  left) and reporting what went; drive the chains with keys or a spring bake), `spring_bake` (secondary motion for bone chains such as hair and tails:
  simulates each chain root and its descendants following the animation under gravity, with
  `stiffness` (default 0.7: how hard each joint is pulled back to its animated shape relative to
  its parent, so groomed hair lags and overshoots on fast moves; a bending constraint between each
  bone and its parent, solved with the bone lengths and pulling both ways, so the swing is the same
  at any `substeps` (4 and 16 agree within 15% on tip lag and overshoot); 1 follows rigidly), and a
  rest-equilibrium term: the pose at the frame range's start is the groom's rest, so at it each
  joint gets the force that cancels gravity there, fixed in its bone's animated frame (stiffness 0
  gets none). A chain of any length then rests on its groom, where the stiffness alone would let
  each joint sag (9.81/fps²)·(1−s)/s off its parent and the sag compound down the chain (a 0.64 m,
  8-bone chain's tip 7-26 cm off at the defaults), while a chain the animation tilts or swings
  still falls toward gravity relative to its tilted rest. `damping` (default 0.25: a swing settles to within
  5% of the chain length about 0.5 s after the motion stops at 24 fps), `drag`, `max_angle`, a
  settling `preroll` (critically damped) and ellipsoid `colliders` riding on animated bones that
  every bone clears along its whole length by `margin` (default 0.005 m); contacts are inelastic
  with friction, so hair resting on a shoulder or in the crease between two colliders stays still,
  and a collider sweeping through a chain pushes it rather than flinging it; keys quaternion
  rotations over the frame range, replacing the chain's earlier keys on a rerun (atomically: the
  scene is only read until the simulation is done, so a bake cancelled before its final write
  leaves the earlier keys and the scene frame as they were; the target animation is the chain's
  at rest rotation, whatever rotation keys it has), and reports each
  chain's `max_tip_lag` and any bone left more than 0.5 mm inside a collider. High stiffness with
  low damping rings: stiffness 0.8 with damping 0.4 is about 0.13 of critical, an 8 Hz ring at 24
  fps), `fit_colliders`
  (ellipsoid colliders fitted to the body instead of typed in: for one or more meshes (body,
  shirt, trousers) skinned or bone-parented to `armature`, groups each bone's rest-pose world
  vertices (weight at least `min_weight`, default 0.5, or only the strongest bone with
  `max_weight_only`; a bone-parented part goes wholly to its `parent_bone`), splits a bone
  into `per_bone` (1-3) lengths, and fits each group the least-volume ellipsoid centred on its
  bounding box that holds `coverage` (default 0.95) of it, plus `margin` (default 5 mm) on each
  radius; the ellipsoids are world-axis-aligned, as the consumers take them, so a diagonal bone
  gets a rounder one; returns `colliders` [{bone, center, radii}] to pass verbatim to
  `spring_bake`, `hair_colliders` (the same without bone) for `hair_strands`, and each fit's
  vertex count and fraction inside)
- **Godot & I/O**: `export_gltf` (whole scene, or just the `objects` named; textures embedded;
  with `vertex_colors` it writes the colour attributes a material reads, or a material-less
  mesh's render colour, and no others), `export_selected_gltf`, `set_godot_custom_properties`,
  `export` (FBX/OBJ/STL/PLY/USD/Alembic), `import` (`target_size` scales an asset to metres)
- **See it**: `viewport_capture` (with shading and view angle), `render` (its caption names the
  Cycles device), `render_animation` (a frame range to `f0001.png ...` in a directory with
  progress per frame; frames already there are skipped, so a rerun resumes; `mp4` also encodes
  `animation.mp4` with Blender's own FFmpeg; the scene's frame, camera and output settings are put
  back), `contact_sheet` (labelled front/right/top/three-quarter views in one image, and `frames`
  to see an animation or turntable as one sheet; works headless)
- **Reference**: `compare_to_reference` (render from a camera and score it against a region of a
  reference image: outline overlap, colour error, which way to move, and a red/blue difference
  image) for iterating a model towards a turnaround sheet; `project_texture` (paint a material
  from front/side/back views projected in world space and blended by facing, no UVs needed; each
  view can keep to its own region with feathered edges, skip the backdrop, or take only pixels
  near the material's own colours, and the material's previous colour shows everywhere else;
  a view's `exclude` areas, `{ellipse: [cx, cy, rx, ry]}` or `{rect: [x, y, w, h]}` in its image
  pixels with an optional `feather`, leave parts of the photo out, such as eye openings and lash
  lines that would paint rims on the lids: `exclude_fill: "surround"` (default) fills each area
  from the photo just past its edge by sampling along the ray from its centre, with no edited
  copy of the image, and `"fallback"` shows the material's previous colour there);
  `projection_fit` (check one view before projecting it: with the same view, origin, scale and
  region, the meshes' orthographic silhouette is rasterised in the image's pixels and compared
  with the image's figure: IoU over the image and the region, centroid and bounding-box
  differences in pixels and metres, a fitted `origin` and `scale` to feed back into
  `project_texture`, and an optional red (mesh only) / blue (image only) difference PNG; keep
  the region to the parts that should agree, e.g. without arms posed differently);
  `paint_region` (paint a soft per-vertex mask from `soft_deform`-style regions (center,
  radius/radii, falloff, mirror_x, strength; combined by MAX or ADD) measured in rest-pose world
  space, stored as a POINT colour attribute so it rides on the vertices and follows the rig; with
  `material`, a Color Attribute node drives the Factor of a Mix (RGBA) node in front of a
  Principled input (Base Color by default) that keeps the input's previous source outside the
  mask and paints `color`/`value` inside it, with any `blend`; a rerun with the same `name`
  replaces the mask and reuses its nodes; `bake_texture` albedo afterwards folds the mix into the
  image. The mask is never left as the mesh's active or render colour, and the glTF exports
  write only the colours a material reads (or a material-less mesh's render colour), so the
  mask does not go out as COLOR_0; the Mix does not survive glTF export either, so bake first);
  `bake_texture` (bake each object's Base Color, projections included, into its own UV image in
  the rest pose, on per-object copies of its materials, so the colour moves with the rig;
  `maps: ["albedo", "normal"]` also bakes procedural bump into a Non-Color tangent-space
  `<object>_normal.png` wired through a Normal Map node, so it survives glTF export and stops
  aliasing in Material Preview);
  `reference_image` (measure a turnaround sheet: scale, per-view origin and region, matching
  orthographic cameras, outline width at given heights); `inflate_silhouette` (a rounded,
  closed solid from an outline polygon or an image region, for hands, ears and leaves);
  `measure` (world-space bounds and height of meshes as rendered, and their width/depth at
  given heights, to check against `reference_image`)
- **Escape hatches**: `get`, `set`, `call_operator` (any data path or operator),
  `execute_python`, and `api_docs` to look up a type, property, enum value or operator argument
  in the running Blender's own API (exact for its version, offline) before guessing one
- **Assets** (opt-in: `BLENDER_MCP_TOOLS=all,assets`): `polyhaven_search`, `polyhaven_import`.
  CC0 HDRIs become the world lighting, textures become PBR materials (`apply_to` puts one on an
  object, replacing a single slot and keeping the rest, and unwraps it if it has no UVs), models
  are imported (`target_size` scales them), each tagged with its source and licence. Downloads
  are cached and MD5-checked. Powered by [Poly Haven](https://polyhaven.com).

- **Batch**: `batch` runs many of the tools above in one call (see below).
- **Jobs**: `job_status`, `job_cancel`, for the long tools started with `background: true` (see
  Long calls)

All tool names carry a `blender_` prefix.

### Batch

`blender_batch` runs a list of tool calls in order in one MCP call, so a long build does not cost
an agent turn per call and a page of output per result. Each call goes through the same path as a
normal call (the tool's schema validation, the input checks, the result size cap); `tool` can be
given with or without the `blender_` prefix.

```json
{"calls": [
  {"tool": "create_object", "args": {"type": "CUBE", "name": "Thing"}, "as": "a"},
  {"tool": "create_object", "args": {"type": "CUBE", "name": "Thing"}, "as": "b"},
  {"tool": "set_transform", "args": {"name": {"$result": "b.name"}, "location": [3, 0, 0]}},
  {"tool": "render", "args": {"resolution_x": 640, "resolution_y": 480}, "as": "shot"}
 ],
 "return": ["b"]}
```

- **Checked first.** Every call's tool name, arguments (against that tool's schema), labels and
  references are checked before anything runs; if any is wrong the batch is refused with all the
  problems listed and nothing changed.
- **References.** `{"$result": "label.path"}` anywhere in `args` is replaced, just before that call
  runs, by part of an earlier call's result: `b.name` above is `Thing.001`, the name Blender gave
  the second cube. A bare label is the whole result; list items are numbered (`objs.objects.0`).
  A path that is not in the result fails that call.
- **No rollback.** It stops at the first failing call. Calls before it stay done. The result is a
  normal (non-error) result whose first fields are `"ok": false` and a `status` such as
  `FAILED at call 3 of 5 (blender_set_transform): ... calls 1-2 took effect and were NOT undone;
  calls 4-5 did not run`, then a summary per completed call, the failing call's `index`
  (1-based), `tool`, `args` and full `error`, and `not_run`.
- **Quiet results.** Each call reports just its tool, label and short output (its `name`,
  `created`, `deleted`, `path`... fields, or the first 200 characters). `return: ["label", ...]`
  (or `["*"]`) gives those calls' full results.
- **Images.** A batch returns no images. `render` and `compare_to_reference` are saved to their
  `path` and the path reported. Given no `path`, the image goes to a per-batch temporary
  directory: later calls in the batch can use it (`{"$result": "shot.path"}`), and when the batch
  ends it is deleted unless the call's label is in `return`, whose result then gives the kept
  path (the summary of a deleted one says `image: temporary, deleted...`). `viewport_capture` and
  `contact_sheet`, which cannot save to a path, are refused inside a batch.
- **Refused inside a batch**: `batch` itself, `open_file`, `new_file`, and `call_operator` with an
  operator that opens, reloads, resets or quits the file (`wm.open_mainfile`, `wm.read_homefile`,
  `wm.revert_mainfile`, `wm.quit_blender`...): a file switch mid-batch leaves every later name
  pointing at a scene that is gone. `execute_python` is allowed, and can do anything.
- **Long calls.** Progress that inner calls report (a render's samples, a simulation's frames) is
  forwarded as the batch's progress, prefixed `call 3/5 blender_render:`, when the client asks for
  progress; nothing on the server times a batch out. A client that times out a call regardless of
  progress will still time out a long batch: give the batch `background: true` (see Long calls).
  Inside a batch, a call's own `background` is ignored and it runs inline.
- **Undo.** In the GUI each inner call pushes its own undo step, as it would on its own; a batch
  is not one undo step.
- Up to 500 calls per batch. It is removed with the other editing tools in read-only mode.

### Long calls

Some MCP clients kill a tool call after a fixed time (10 minutes, say) even while progress
notifications flow. `render_animation`, `spring_bake`, `simulate`, `bake_texture` and `batch`
therefore take `background: true`: the call starts a job and returns `{"job_id": 3, "tool": ...}`
at once.

- `blender_job_status {job_id, wait_seconds}` gives the job's `state` (`running`, `done`, `failed`,
  `cancelled`), `progress` (`fraction` 0-1 and the tool's last progress `message`), `started`,
  `elapsed_seconds`, and once it ends the tool's normal `result` or its `error`. `wait_seconds`
  (up to 50) blocks until the job ends or the wait runs out, so polling costs one call a minute or
  less. Without `job_id` it lists the last 20 jobs; a finished job's result stays readable.
- `blender_job_cancel {job_id}` cancels the job. `spring_bake` leaves the armature as it was,
  `render_animation` keeps the frames already written (run it again to resume), a batch stops
  between calls and reports the ones it completed.
- **One job at a time.** While a job runs, every other call that reaches Blender (and a second
  job) is refused: `Blender is busy with job 3 (blender_spring_bake, 45%: frame 76/168); poll
  blender_job_status or blender_job_cancel`. The add-on runs one request at a time on Blender's
  main thread, so a queued call would wait as long as the job and hit the same client timeout,
  and one run between the job's steps would change the scene mid-bake. The job tools and calls
  that do not reach Blender keep working.
- Jobs live in the server process: they end with it.

## Security

Anything that can reach the add-on's socket can run Python in your Blender.
For an MCP server that is the job, but "anything" has to mean *your agent*.

- **Token.** The add-on serves nothing until a client presents a token. The
  GUI add-on keeps it in `~/Library/Application Support/blender-mcp/token`
  (`~/.config/blender-mcp/token` on Linux, `%APPDATA%\blender-mcp\token` on
  Windows), readable only by you. A headless Blender gets a fresh random one
  per launch, passed in its environment and never written to disk. Other
  local processes and other users on the machine are refused before any
  command runs. Before the token, the open file's path isn't revealed either.
- **`BLENDER_MCP_PYTHON=off`** removes `blender_execute_python`, and limits
  every path, property key and `$ref` a caller writes to plain data paths:
  attributes and literal subscripts, with no calls, expressions or dunder
  names. Removing the one tool isn't enough by itself: the generic
  `get`/`set` tools hand their paths to Python, and Python sandboxes leak.
- **`BLENDER_MCP_READ_ONLY=1`** registers only the tools that don't change the
  scene or write files (plus the captures, which can switch viewport shading).
- **Always blocked:** operators that run scripts, install add-ons or rewrite
  Blender's preferences (`script.*`, `preferences.*`, `extensions.*`,
  `wm.addon_install`, `wm.save_userpref`, `wm.url_open`, …).

Opening a `.blend` with `blender_open_file` follows Blender's own *Auto Run
Python Scripts* preference, which is off by default; leave it off.

## Development

```sh
go test ./...                                          # unit tests
BLENDER_MCP_INTEGRATION=1 go test ./internal/server    # every tool against a real headless Blender
```

The integration test is one modelling session through every tool, ending
in a glTF export, an import round-trip and a save/reopen. It fails if a
registered tool has no step in it. Alongside it, `TestParityWithOriginal`
replays the original server's 21 tools in its call shape, and focused
sessions cover raw Python, textures (with pixel checks), truncation, the
reference tools and crash recovery.

CI runs both on every pull request, the second against the latest Blender.
To release, tag a commit on `main`: `git tag v0.1.0 && git push origin v0.1.0`.
If CI passes on the tag, the binaries are published as a GitHub release.

Layout: `cmd/blender-mcp` (entry point), `internal/server` (the tools),
`internal/bridge` (the connection, and finding or starting Blender),
`internal/addon` (the shim, embedded), `internal/imagecap` (fitting captures
to the 2000 px limit), `internal/install`.

## Licence

MIT, see [LICENSE](LICENSE).

Inspired by [blender-mcp](https://github.com/ricky-yosh/blender-mcp) by Ricky
Yoshioka. This is an independent implementation and contains none of its code.
