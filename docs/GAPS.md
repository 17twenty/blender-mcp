# MCP gaps

Found by building a rigged, film-quality character through the MCP alone (the
hill-climb, December 2026). Each entry says where it showed up. Open items are
the queue for the next fix round; fixed ones name the commit.

## Open

| # | Gap | Seen in | Suggested fix |
|---|---|---|---|
| G1 | A material with `transmission` (the eye's cornea) shows as a mirror ball in Material Preview and EEVEE: without the material's screen-space refraction, glass shows only the world probe, so the iris behind vanishes. Cycles renders it right. Turning on the material's refraction plus scene-wide EEVEE ray tracing brought the iris back but made the shirt and hair visibly noisy, so scene-wide ray tracing is not the fix | close-up of the final character's face | for an eye, a cornea that EEVEE can show without ray tracing (e.g. transmission off, low alpha with a strong specular), or the refraction flag alone with the trade-off stated; measure both in EEVEE and Cycles before choosing |
| G7 | `bake_texture` bakes Base Color only. Procedural bump detail (the trousers' sub-millimetre weave waves) stays procedural: it aliases into broad horizontal stripes in Material Preview, and glTF/Godot export drops it entirely | unrigging walkthrough, front view | bake a normal map too (`maps: ["albedo", "normal"]`), wired through a Normal Map node, so the weave is filtered like a texture and survives export |
| G8 | The connected MCP (the shared install) does not list `blender_measure` or the other hill-climb tools: they are only in the worktree build, so a session using the shared server falls back to `blender_get` expressions | unrigging walkthrough | update the shared install once the PRs are merged (needs Nick's approval) |
| G9 | No single "remove the rig" operation: it took apply-modifier ×6, a parent clear on 41 objects, a check for constraints and drivers, and a delete | unrigging walkthrough | maybe a `blender_unrig` (bake the current pose into the meshes, clear bone parents keeping transforms, delete the armature, report what referred to it); low priority, it is four ordinary steps |
| G10 | No way to render an animation: `blender_render` does one frame, so the 108-frame spin took a driver loop of `set_frame` + `render` calls and a separate ffmpeg encode | spin-and-wave animation | `blender_render_animation`: frame range, output dir, PNG frames plus an optional MP4, progress as it goes, skips frames already on disk so it resumes |
| G11 | Animating bones is awkward. `pose_bone` keys one frame at a time as quaternions, so a spin past 180° between keys goes the short way round. `animate` handles many keys but wants radians and a raw `pose.bones["x"].rotation_euler` path, and only works after switching the bone to Euler with `blender_set` | spin-and-wave animation | `animate` takes `bone=` and degrees, and switches that bone to Euler itself (saying so in the result) |
| G12 | Cycles rendered on the CPU although the M2 GPU (Metal) was enabled in preferences; `set_render_settings` has no device option and does not report which device it uses. On the GPU a 864×1080, 128-sample frame took about 13 s (CPU not timed) | timing the animation render | `device` on `set_render_settings` (GPU when one is enabled), reported in the result and in `blender_status` |
| G13 | Chains of dependent calls cost one agent turn each, plus results nobody reads (a whole character build is ~588 calls; the hill-climb only managed it through an outside Python driver, which MCP clients without a shell cannot use) | the whole hill-climb; the set-frame/render and camera chains of the animation | `blender_batch`: run many tool calls in order in one call, as far as they go. No rollback (decided): on the first failure stop and report what completed, what each created, and the failing call's error. References to earlier calls' results, quiet results by default |
| G2 | Nothing can smooth a region of a mesh: a hard step at the wrist shows in every hand render | B4, final | a `smooth` op in `soft_deform` (Laplacian smoothing of the vertices in the falloff region) |
| G3 | `hair_strands` `cut` needs strands longer than the hem, so the front strands (which never reach the cut) come out long too and hang in front of the torso | B2 | per-region length (shorter at the front), or a front/back length split |
| G4 | `hair_strands` `part_cover` switches strands across the part wherever it is set; at 0.008 m it still erased the parting line | B2, final | a fraction of strands per distance band, with a test that the part stays visible (crossings below a ceiling as well as above a floor) |
| G5 | Hair shading: a bright strip along the part and a broad highlight on the back | final | anisotropic shading along the strand UV that `hair_strands` already writes; needs a look at the material the tool sets up |
| G6 | Projecting a photo onto the hands needs the hand pose to line up with the photo, and nothing helps line them up: the arm projection had to stop at the wrists | final | a registration aid: report where the mesh's silhouette and the image's outline disagree for a view, or fit a 2D offset/scale per region |

## Asset fixes, not tool gaps

- The lid opening sat 2 mm toward the nose, so each iris was off-centre and the eyes read as looking sideways (B5).

## Fixed

| Gap | Fix |
|---|---|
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
