# Parity with the servers blender-mcp replaces

blender-mcp (Go) was rewritten from
[ricky-yosh/blender-mcp](https://github.com/ricky-yosh/blender-mcp), a Python
FastMCP server (local copy `~/Projects/blender-mcp`, read in full on
2026-12-31). Most users will also compare it with
[ahujasid/mcp-for-blender](https://github.com/ahujasid/mcp-for-blender). This
page records, tool by tool, whether we do the same, more, something
different on purpose, or less.

**Status of the evidence.** Rows marked *(read)* are from reading both
codebases. Rows marked *(tested)* are proven by a test, named in the row.
The parity integration test (Phase 2 of the goal) will move the original's
rows from *read* to *tested*.

Statuses: **same**; **superset** (same call works, more is available);
**different by design** (with the reason); **missing** (to build or decline).

## The original: ricky-yosh/blender-mcp

21 tools in `server.py`, each forwarding to a `cmd_*` handler in `addon.py`
over a new TCP connection to `localhost:9877`.

### A difference that affects every tool: argument nesting

Every original tool takes one pydantic model argument named `params`
(`async def blender_get_object_info(params: GetObjectInput)`). FastMCP exposes
that as an input schema with a single property, so the call on the wire is
`{"params": {"name": "Cube"}}`. Ours take the fields flat: `{"name": "Cube"}`.
A model reads the schema each session and adapts. A script, saved prompt or
test harness that replays the original's raw JSON would not. *(read)*
**Decision pending Phase 2:** accept a `params` wrapper as an alias, or
document the break.

### Tool by tool

| Original tool | Original inputs (defaults) | Original returns | Ours | Status |
|---|---|---|---|---|
| `blender_get_scene_info` | – | scene name, frame range, fps, render engine, object count, objects (name, type, location, rotation, scale, visible) | same name | superset *(read)* |
| `blender_list_objects` | `type?` | `[{name, type, location}]` | same | same or superset *(read)* |
| `blender_get_object_info` | `name` | name, type, transform, dimensions, visible, parent, children, materials, custom properties; mesh vertex/edge/polygon counts; armature bones | same name; also world location, collections, modifiers, constraints, rotation in degrees | superset *(read)* |
| `blender_create_object` | `name` **required**, `type` = CUBE (CUBE, SPHERE, CYLINDER, PLANE, CONE, TORUS, EMPTY), `location` = [0,0,0], `scale` = [1,1,1] | `{created, type}` | `type` **required**, `name` optional; 14 types (adds UV/ICO sphere, circle, grid, monkey, text, curve), `size`, `rotation`, `collection`, `options` | **missing: type default** *(read)*. A call that omits `type`, valid in the original, fails here. To build (Phase 6). |
| `blender_delete_object` | `name` | `{deleted}` | same, plus `names` | superset *(read)* |
| `blender_set_transform` | `name`, `location?`, `rotation_euler?` (radians), `scale?` | name, location, rotation_euler, scale | same, plus `rotation` in degrees | superset *(read)* |
| `blender_set_name` | `name`, `new_name` | `{old_name, new_name}` | same | same *(read)* |
| `blender_list_materials` | – | `[{name, users, use_nodes}]` | same | same *(read)* |
| `blender_create_material` | `name` | `{created}` | same, plus optional PBR fields | superset *(read)* |
| `blender_assign_material` | `object`, `material` (replaces slot 0, or appends) | `{object, material}` | same, plus `slot` | superset *(read)* |
| `blender_set_material_color` | `material`, `color` (3 or 4 floats) | `{material, color}` | same | same *(read)* |
| `blender_set_material_pbr` | `material`; `metallic`, `roughness`, `alpha` 0–1; `ior` 1–3; `emission` (3 floats); `emission_strength` ≥ 0, **validated** | `{material, updated}` | adds `color`, `specular`, `coat`, `subsurface`, `transmission`; **no range validation** | **missing: validation** *(read)*. `roughness: 7` is refused there and sent to Blender here. To build (Phase 6). |
| `blender_create_armature` | `name` = "Armature", `location` | `{created, type}` | same, plus `bones` | superset *(read)* |
| `blender_list_actions` | – | `[{name, frame_range, users}]` | same | same *(read)* |
| `blender_set_keyframe` | `object`, `frame`, `data_path` = "location" (keys the current value) | `{object, frame, data_path}` | same, plus `value`, `index` | superset *(read)* |
| `blender_export_gltf` | `path` **required**, `format` = GLB, `apply_modifiers` = true, `animations` = true, `skins` = true, `shape_keys` = true, `tangents` = false, `vertex_colors` = true, `cameras` = false, `lights` = false | `{exported, format}` | `path` optional (`//export.glb`), plus `extras`, `objects` | superset, and fixes two faults below *(read)* |
| `blender_export_selected_gltf` | as above, current selection | as above | same, plus `objects` | superset *(read)* |
| `blender_set_godot_custom_properties` | `object`, `properties` | `{object, properties_set}` | same | same *(read)*; and the properties now reach the GLB (fault 2 below) |
| `blender_execute_python` | `code`; namespace `bpy`, `mathutils`, builtins; `_result` returned as `str(_result)`; no stdout capture | `{executed: true, output}` | same name; returns `{stdout, result}` with `result` as JSON | **different** *(read)*; the decision is recorded in Phase 3 |
| `blender_set_render_settings` | `engine` (hint names `BLENDER_EEVEE_NEXT`), `resolution_x`, `resolution_y`, `fps` 1–240 | `{updated}` | adds `samples`, `film_transparent`, `resolution_percentage` | superset *(read)* |
| `blender_check_connection` | – | `{connected, host, port}` | **missing**; ours is `blender_status` (version, GUI or headless, file, unsaved changes) | **missing** *(read)*. Alias to build (Phase 6). |

### Faults in the original that we do not copy

To be confirmed through the parity test, then listed in the README as fixed.

1. **`export_colors` breaks export on Blender 4.2 and later.**
   `cmd_export_gltf` always passes `export_colors=`, a parameter Blender
   renamed to `export_vertex_color`, so every export raises there.
   *(tested directly on Blender 5.3.1: `export_scene.gltf(export_colors=True)`
   raises `TypeError: keyword "export_colors" unrecognized`)*
2. **Custom properties never reach Godot.** `export_extras` is never set, so
   what `set_godot_custom_properties` writes is dropped from the GLB, which
   defeats that tool. Ours has `extras` (default on). *(read)*
3. **Long scripts silently lose their result.** `run_in_main_thread` waits
   30 s for the main thread and then returns `None`, so the tool reports
   `{"status": "ok", "result": null}` while the script carries on running.
   The client's socket timeout is also 30 s. *(read)*
4. **A new TCP connection per call, and one client.** The server accepts a
   single connection at a time. *(read)*
5. **`BLENDER_EEVEE_NEXT` is not an engine in Blender 5.x.** The tool's
   description suggests it. *(tested directly on Blender 5.3.1: the engines
   are `BLENDER_EEVEE`, `BLENDER_WORKBENCH` and `CYCLES`, and setting
   `BLENDER_EEVEE_NEXT` raises "enum not found")*

### Connection

| | Original | Ours |
|---|---|---|
| Port | 9877 (`localhost`) | **9878**, `BLENDER_MCP_PORT`. Different by design: so both can run side by side during a migration. An old client config pointing at 9877 reaches nothing. |
| Auth | none | token file, so another local process can't drive Blender |
| Headless | no | starts a headless Blender when none is open |
| Clients | one at a time | many (Phase 7 confirms live) |

## The widely used one: ahujasid/mcp-for-blender

Surveyed on 2026-12-31 from the current repo. The old `ahujasid/blender-mcp`
name redirects there. It has about 42.7k stars, `pyproject.toml` version
2.7.1, add-on 2.12, and the last commit is `b4b723b` (2026-12-29). Sources
read: `README.md`, `src/blender_mcp/server.py` and `addon.py` on `main`.

**It has changed since the goal's survey of 2026-12-30.** The Poly Haven
tool family (`get_polyhaven_status`, `get_polyhaven_categories`,
`search_polyhaven_assets`, `download_polyhaven_asset`, `set_texture`) has
become two tools, `search_assets` and `import_asset`, across Poly Haven,
Sketchfab and Poly Pizza. `set_texture` and `get_viewport_screenshot` are
now add-on commands the server calls internally, not MCP tools. There are
no MCP prompts any more (`asset_creation_strategy` is gone), and three
resources (`blender://object|material|collection/{name}`) instead. The
default port is 9876; the add-on can allow remote connections, with no
authentication.

| Capability (their tool) | Theirs | Ours | Status |
|---|---|---|---|
| Scene summary (`get_scene_info`: `query`, `root`, `fields`, `limit`) | filtered text summary with mesh/rig health | `get_scene_info`, `list_objects`, `get_object_info`, `mesh_check`, `check_game_ready` | superset in coverage. Their query/field filter on one call is **missing**; low value, since our tools are narrower. *(read)* |
| Raw Python (`execute_blender_code`) | fresh namespace `{"bpy": bpy}`, stdout captured, returns the string "Code executed successfully: {stdout}"; errors with type, message and traceback; server timeout 180 s; optional safe-mode regex check | `execute_python`: `{stdout, result}`, traceback on error, no timeout; off with `BLENDER_MCP_PYTHON=off` | superset: we also return `_result`. Tested in Phase 3. *(read)* |
| See the scene (`look`: viewport, camera, angles, frames; shading; `max_size`) | one image | `viewport_capture` (shading, view), `render`, `contact_sheet` (labelled multi-view) | same coverage *(read)*. Their `frames` (several frames in one image) is **missing**; it overlaps the "sprite and turntable" gap. |
| Asset search (`search_assets`) | Poly Haven, Sketchfab, Poly Pizza | `polyhaven_search` (opt-in `assets` group) | **missing: Sketchfab and Poly Pizza**. Poly Haven same. *(read)* |
| Asset import (`import_asset`, `apply_to`, `target_size`) | downloads and imports; Poly Haven textures go through `set_texture` | `polyhaven_import` (`apply_to`, `resolution`) | same for Poly Haven. **`target_size` (scale an import to a size) is missing.** *(read)* |
| Texture onto an object (`set_texture`, internal) | new material per object; **removes all the object's slots**; wires colour (sRGB), roughness, metallic, normal (through a Normal Map node, preferring GL), displacement (Non-Color); relies on existing UVs | `polyhaven_import apply_to` also **clears all slots**, and relies on existing UVs; `add_texture` wires a single map | same, and both are hobbled the same way. Phase 4: keep other slots, unwrap when there are no UVs, and check the colour spaces and normal map wiring against theirs. *(read)* |
| Poly Haven categories (`get_polyhaven_categories`, old) | now the `category` filter on `search_assets` | `polyhaven_search` `category` | same *(read)* |
| AI generation (`generate_3d`, `rig_model`, `generate_gaussian_world`, `generate_image`, `generate_video`) | Tripo, Hunyuan3D, Rodin, Meshy, World Labs, fal; each behind an add-on toggle, some paid | none | **declined**: each needs a third-party account and key, often paid. Our `assets` group is the place if one is ever wanted. Humanoid rigging without a service is covered differently by `auto_skin` and `rig_mechanical`. |
| Cloud rendering (`render_cloud`) | RenderBoy, paid | none | **declined**: paid third-party service. |
| Telemetry and feedback (`disable_telemetry`, `record_trajectory_feedback`) | collects prompts, code, screenshots and scene data by default | we collect nothing | **declined by design**: no telemetry. |
| Chat-app UI (`search_mentions`, `open_viewport`, `viewport_latest`, `viewport_capture`, `viewport_pick`) | serve their client app's viewport panel and @-mentions | none | **declined**: tied to their app, not to MCP clients in general. |
| Add-on status (`get_addon_status`, optional self-update) | version match, enabled services | `blender_status`; the protocol check refuses a mismatched add-on; `blender-mcp reload` | same; self-update from a tool call **declined** (it writes into Blender's add-on folder). |
| Remote Blender (`--host`, `BLENDER_HOST`, allow remote connections) | yes, no auth (README suggests an SSH tunnel) | loopback only | **missing**. Phase 6 decides: remote needs auth first, and we have a token. |
| Resources (`blender://object/{name}` and others) | 3 resource templates | none | **missing**; low value next to `get_object_info`. Phase 6 decides. |

## Our tools with no counterpart in either

85 tools in 15 groups (`BLENDER_MCP_TOOLS` picks groups). Beyond the
original's 21: scene files (`new_file`, `open_file`, `save_file`,
`set_frame`, `status`); object editing (`apply_transform`, `duplicate`,
`join`, `parent`, `origin`, `visibility`, `select`, `shade`, collections,
`create_mesh`); mesh (`edit_mesh`, `uv_unwrap`, `boolean`, `loft`);
modifiers; node editing (`add_node`, `link_nodes`, `add_texture`, ...);
cameras, lights, world and constraints; animation (`animate`, `add_bones`);
generic import/export; captures (`viewport_capture`, `render`,
`contact_sheet`); physics; text and `separate`; checks (`mesh_check`,
`mesh_repair`, `check_game_ready`); rigging (`auto_skin`, `pose_bone`,
`rig_mechanical`); reference work (`compare_to_reference`,
`project_texture`, `reference_image`, `inflate_silhouette`); and the generic
`get`, `set` and `call_operator`.

## Known hobbles found during the inventory

- **Poly Haven `apply_to` wipes the object's other material slots.**
  `internal/server/assets.go` clears every slot and then appends the new
  material, and it leaves UVs to the agent. ahujasid's `set_texture` does
  the same, so this matches the reference rather than lagging it. The goal
  still asks for better: keep the other slots, and unwrap when there are no
  UVs (Phase 4).
