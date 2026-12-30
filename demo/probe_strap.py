import bpy, time, sys

bpy.ops.wm.read_homefile(use_empty=True)
bpy.ops.import_scene.gltf(filepath="/Users/nickglynn/Projects/blender-mcp-go/demo/camera/Camera_01_2k.gltf")
body = bpy.data.objects["Camera_01"]
strap = bpy.data.objects["Camera_01_strap"]
print("PROBE strap", len(strap.data.vertices), "verts", len(strap.data.polygons), "faces; dims", tuple(round(d, 3) for d in strap.dimensions),
      "loc", tuple(round(x, 4) for x in strap.location), "parent", strap.parent)
print("PROBE body dims", tuple(round(d, 3) for d in body.dimensions), "loc", tuple(round(x, 4) for x in body.location))
import mathutils
ws = [strap.matrix_world @ v.co for v in strap.data.vertices]
print("PROBE strap world z range", round(min(v.z for v in ws), 4), round(max(v.z for v in ws), 4),
      "xy radius max", round(max((v.x**2 + v.y**2) ** 0.5 for v in ws), 4))
wb = [body.matrix_world @ v.co for v in body.data.vertices]
print("PROBE body world z min", round(min(v.z for v in wb), 4))
# loose parts in body?
import bmesh
bm = bmesh.new(); bm.from_mesh(body.data)
print("PROBE body material slots", [s.material.name for s in body.material_slots])
counts = {}
for f in bm.faces: counts[f.material_index] = counts.get(f.material_index, 0) + 1
print("PROBE faces per material", counts)
