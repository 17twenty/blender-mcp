# MCP gaps

Found by building a rigged, film-quality character through the MCP alone (the
hill-climb, December 2026). Each entry says where it showed up. Open items are
the queue for the next fix round; fixed ones name the commit.

## Open

| # | Gap | Seen in | Suggested fix |
|---|---|---|---|
| G8 | The connected MCP (the shared install) does not list `blender_measure` or the other hill-climb tools: they are only in the worktree build, so a session using the shared server falls back to `blender_get` expressions | unrigging walkthrough | update the shared install (approved; after round 2) |
| G18 | Nothing in the MCP can paint out part of a reference image (the photo's eyes, which projected onto the lids as pink rims). Done outside with a script on a copy (`hillclimb/run/ref_clean.py`, with Nick's approval) | cleaning the face reference | a per-view `exclude` list of ellipses/rects in `project_texture` that fills from the surrounding projected colour, so the reference stays untouched |
| G27 | `spring_bake`'s swing still depends on substeps (1 substep swings about half as much as 16; only the resting sag is exact), and there is no gravity-independent shape stiffness | writing G23 | an opt-in shape stiffness; a swing-preserving pull that still settles |

## Asset fixes, not tool gaps

- The lid opening sat 2 mm toward the nose, so each iris was off-centre and the eyes read as looking sideways (B5).

## Fixed

| Gap | Fix |
|---|---|
| G1: glass showed only the world in EEVEE (the cornea) | the material flag plus a warning (`e4a275d`); `blender_create_light_probe` with `inside` placement between the glass and what is behind it, with a small near clip (`4e2cf34`). Works without scene ray tracing at 1 m and cornea scale; not yet checked in Material Preview |
| G5: hair shaded as a blotchy highlight and a bright part strip | `hair_strands` `shading: {}` builds an anisotropic material along HairUV with per-strand variation (`bb8a33b`); Cycles measured, EEVEE not |
| G6: nothing measured how a reference view lines up with the mesh | `blender_projection_fit` (`7f3202e`): IoU, centroid and box offsets, and a fitted origin/scale to feed back into `project_texture`, with a diff overlay |
| G14: `unrig` missed armature-parented meshes and driver links | bakes ARMATURE-parent deform, reports drivers (`2928ebb`) |
| G15: strands shortened by `front_length` bent as sharply as a long strand over a third of the distance, so face-framing strands dropped over the eyes | shortened strands follow the full-length path and end sooner (`e19215f`) |
| G16: a glass cornea showed the iris in no EEVEE setup (the probe is looked up by direction only, so it sees the pupil behind) | `create_material eye_cornea` (`8b1d356`): Fresnel glossy over Transparent, iris shows in EEVEE and Cycles |
| G17: the hair material was a lighter, greyer brown in EEVEE (EEVEE ignores anisotropy and strand self-shadowing) | a separate EEVEE output in the hair material (`9b303e8`); EEVEE within ΔE 1–2 of Cycles, Cycles unchanged; no highlight band in EEVEE |
| G19: the hair was rigid (bone-parented to the head) | `blender_hair_rig` (`a03bbda`): chains clustered from the strands, hair weighted to head + chains, rest pose exact |
| G20: no secondary motion | `blender_spring_bake` (`68f1ec5`): position-based chains with bone-riding ellipsoid colliders, baked to quaternion keys; settles ~0.8 s after motion stops at the defaults |
| G21: nothing measured interpenetration over an animation | `blender_check_intersections` (`f39c7b7`): per-frame depth from evaluated meshes, exact on the analytic test |
| G22: `animate` ignored `interpolation` (keys always BEZIER in Blender 5.x) | each key's interpolation is set through the action's channelbag (`8d10612`) |
| G23: `spring_bake` stiffness depended on substeps; the groom sagged 4.3 cm at frame 1 | stiffness converted per substep as a spring, default 0.7: 7 mm rest sag per joint at any substep count; critically damped preroll (`1bad310`) |
| G24: only joints collided, so bones cut through the shoulder (hair up to 9.6 cm inside the shirt) | whole-bone segment collision with a `margin` (`1bad310`) |
| G25: colliders were typed in by hand and too small | `blender_fit_colliders` (`5232731`): least-volume ellipsoids per bone from the skinned body, in spring_bake's shape |
| G26: `hair_rig` could not re-rig and blended across the shoulder | `replace: true` and `max_blend_distance` (`37d3ba2`) |
| G28: `check_intersections` gave deep false positives (2.4–2.6 cm) against a mesh with non-manifold edges (the Head) | meshes that are not closed are decided by 5-ray parity, 4 votes to count as inside (`51a4d8c`); on the character the remaining 735 sampled hair points are really 1–7 mm under the scalp (roots), confirmed by a brute-force winding number |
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
