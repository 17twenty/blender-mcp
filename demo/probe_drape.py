import bpy, time, math, sys

OUT = "/Users/nickglynn/Projects/blender-mcp-go/demo/"
bpy.ops.wm.read_homefile(use_empty=True)
bpy.ops.import_scene.gltf(filepath=OUT + "camera/Camera_01_2k.gltf")
body = bpy.data.objects["Camera_01"]
strap = bpy.data.objects["Camera_01_strap"]

# Same setup as the demo: scale 10, sit on a plinth top at z 0.6.
for o in (body, strap):
    o.rotation_mode = "XYZ"
    o.scale = (10, 10, 10)
    o.location = (0, 0, 0.6)
bpy.context.view_layer.update()
with bpy.context.temp_override(selected_editable_objects=[body, strap], active_object=body, object=body):
    bpy.ops.object.transform_apply(location=False, rotation=False, scale=True)

bpy.ops.mesh.primitive_cylinder_add(vertices=64, radius=1.3, depth=0.6, location=(0, 0, 0.3))
plinth = bpy.context.active_object
bpy.ops.mesh.primitive_plane_add(size=40)
floor = bpy.context.active_object

import bmesh
def parts(me):
    bm = bmesh.new(); bm.from_mesh(me); bm.verts.ensure_lookup_table()
    seen, n = set(), 0
    for v in bm.verts:
        if v.index in seen: continue
        n += 1; stack = [v]
        while stack:
            x = stack.pop()
            if x.index in seen: continue
            seen.add(x.index)
            stack.extend(e.other_vert(x) for e in x.link_edges)
    bm.free(); return n
print("PROBE strap loose parts before merge", parts(strap.data), "verts", len(strap.data.vertices))
bm = bmesh.new(); bm.from_mesh(strap.data)
bmesh.ops.remove_doubles(bm, verts=bm.verts, dist=0.002)
bm.to_mesh(strap.data); bm.free()
print("PROBE after merge parts", parts(strap.data), "verts", len(strap.data.vertices))

# Pin: strap vertices inside the body's footprint (where it threads the lugs).
bb = [body.matrix_world @ __import__("mathutils").Vector(c) for c in body.bound_box]
lo = [min(v[i] for v in bb) for i in range(3)]
hi = [max(v[i] for v in bb) for i in range(3)]
margin = float(sys.argv[-1]) if sys.argv[-1].replace(".", "").isdigit() else 0.08
pin = strap.vertex_groups.new(name="pin")
idx = [v.index for v in strap.data.vertices
       if all(lo[i] - margin <= (strap.matrix_world @ v.co)[i] <= hi[i] + margin for i in range(3))]
pin.add(idx, 1.0, "REPLACE")
print("PROBE pinned", len(idx), "of", len(strap.data.vertices))

for o in (plinth, floor, body):
    o.modifiers.new("Collision", "COLLISION")
    o.collision.thickness_outer = 0.01
cloth = strap.modifiers.new("Cloth", "CLOTH")
s = cloth.settings
s.quality = 6
s.mass = 0.15
s.tension_stiffness = s.compression_stiffness = 40
s.bending_stiffness = 2
s.vertex_group_mass = "pin"
cloth.collision_settings.distance_min = 0.008
cloth.collision_settings.use_self_collision = False
cloth.point_cache.frame_end = 80

scene = bpy.context.scene
t = time.time()
for f in range(1, 61):
    scene.frame_set(f)
print("PROBE 60 frames in %.1fs" % (time.time() - t))

dg = bpy.context.evaluated_depsgraph_get()
ev = strap.evaluated_get(dg)
ws = [ev.matrix_world @ v.co for v in ev.data.vertices]
r = lambda v: (v.x ** 2 + v.y ** 2) ** 0.5
outside = [v for v in ws if r(v) > 1.32]
print("PROBE z range %.3f..%.3f; outside-edge verts %d, their z %.3f..%.3f" % (
    min(v.z for v in ws), max(v.z for v in ws), len(outside),
    min((v.z for v in outside), default=0), max((v.z for v in outside), default=0)))

bpy.ops.object.camera_add(location=(3.2, -4.6, 2.3), rotation=(math.radians(76.5), 0, math.radians(34.8)))
scene.camera = bpy.context.active_object
bpy.ops.object.light_add(type="SUN", rotation=(0.7, 0, 0.5))
scene.render.engine = "BLENDER_WORKBENCH"
scene.render.resolution_x, scene.render.resolution_y = 960, 540
scene.render.filepath = OUT + "probe_drape.png"
bpy.ops.render.render(write_still=True)
print("PROBE rendered")
