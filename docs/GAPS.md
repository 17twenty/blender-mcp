# MCP gaps

Found by building a rigged, film-quality character through the MCP alone (the
hill-climb, December 2026). Each entry says where it showed up. Open items are
the queue for the next fix round; fixed ones name the commit.

## Open

| # | Gap | Seen in | Suggested fix |
|---|---|---|---|
| G1 (part) | Glass in EEVEE: no material setting alone shows what is behind a transmissive surface. It takes scene ray tracing with a `screen_trace_thickness` larger than the gap behind the glass (default 0.2 fails, 2.0 worked), or a Sphere light probe between the glass and what is behind it. Scene ray tracing made hair and cloth noisy in Material Preview. The tools now set the material flag and warn (`e4a275d`); they do not place a probe | close-up of the final character's face | a helper that places a light probe inside an eye, or an eye cornea that needs neither; check in Material Preview, which the headless tests cannot capture |
| G5 | Hair shading: a bright strip along the part and a broad highlight on the back | final | anisotropic shading along the strand UV that `hair_strands` already writes; needs a look at the material the tool sets up |
| G6 | Projecting a photo onto the hands needs the hand pose to line up with the photo, and nothing helps line them up: the arm projection had to stop at the wrists | final | a registration aid: report where the mesh's silhouette and the image's outline disagree for a view, or fit a 2D offset/scale per region |
| G8 | The connected MCP (the shared install) does not list `blender_measure` or the other hill-climb tools: they are only in the worktree build, so a session using the shared server falls back to `blender_get` expressions | unrigging walkthrough | update the shared install once the PRs are merged (needs Nick's approval) |
| G14 | `blender_unrig` does not report a mesh parented with parent type ARMATURE but no Armature modifier (it loses its deformation silently), or a child linked to the rig only by a driver | writing G9 | report both under `still_referring` |

## Asset fixes, not tool gaps

- The lid opening sat 2 mm toward the nose, so each iris was off-centre and the eyes read as looking sideways (B5).

## Fixed

| Gap | Fix |
|---|---|
| G2: nothing could smooth a region of a mesh (the wrist step) | `soft_deform` `smooth` op (`9971ee3`); curvature smoothing by default so a limb does not thin |
| G3: front hair strands came out as long as the back | `hair_strands` `front_length` / `side_length` (`99e81de`) |
| G4: `part_cover` erased the parting | `part_cover_fraction`, default 0.2, a quota per distance band (`99e81de`); the default drops from the old 0.5 share |
| G7: `bake_texture` baked Base Color only, so procedural bump aliased (the trouser moiré) and was lost on export | `maps: ["albedo", "normal"]` bakes a tangent-space normal map (`67cd06b`) |
| G9: no single "remove the rig" operation | `blender_unrig` (`71b4c59`) |
| G10: no way to render an animation | `blender_render_animation` (`8406998`): resumable PNG frames, optional MP4 |
| G11: bone keys were quaternions (spins went the short way) and `animate` wanted radians and raw paths | `animate` `bone=` in degrees, switching the bone to Euler (`09489b5`) |
| G12: Cycles silently rendered on the CPU with a GPU enabled | `set_render_settings` `device`; renders report the device (`8406998`). GPU is not made the default |
| G13: each dependent call cost an agent turn | `blender_batch` (`3769019`): runs as far as it can, no rollback, reports progress and the failing call |
| `join_objects` crashed Blender when `into` was also in `objects` | `f7341a0` drops repeated names from operator selections |
| Sphere `size` read as a diameter | the schema says which primitives take a radius ("a 1 m ball is size 0.5") |
| No mesh from cross-sections; no render-vs-reference score; no turnaround loader; no front/side/back projection; no outline-to-solid | `loft`, `compare_to_reference`, `reference_image`, `project_texture`, `inflate_silhouette` |
| No world-space bounds or height cuts | `blender_measure` (`617385b`) |
| Nothing could attach an object to one bone, or constrain a bone | `set_parent bone=` (`f84f630`); `add/remove_constraint bone=/subtarget=` (`7948e7e`) |
| No hair groom | `blender_hair_strands` (`8b18873`), then the collider, comb, cut, part cover and strand UV fixes |
| `render engine: "EEVEE"` failed with a raw TypeError; no one-off render size; unknown object names returned a traceback | `fc388f9` |
| Node socket keys had to be strings | `55069aa` |
| No way to reshape an existing mesh (the face could only change by recomputing its vertices outside the MCP) | `blender_soft_deform` (`ae6e669`) |
| A projected view painted black where its image was empty | `909c2e8` falls back to the material's own colour |
| Projected views could not be limited to matching colours or feathered at region edges | `293a762`, `ada3716` |
| Projected textures slid when the rig moved (world-space lookup) | `blender_bake_texture` (`a3443ca`, `fd77f25`) bakes them into UV images |
