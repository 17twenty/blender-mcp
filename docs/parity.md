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

*Survey in progress; this section is filled from the current repo.*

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
  material, and it leaves UVs to the agent. This is the case the goal calls
  out: to fix in Phase 4 (keep other slots; unwrap when there are no UVs).
