"""Blender MCP shim.

The Python half of github.com/17twenty/blender-mcp, and deliberately the
smallest part. Blender's API (bpy) exists only inside Blender's embedded
Python, so something here must run in it, but nothing here knows what a tool
is. Every tool lives in the Go binary and is built from the generic steps
below, so adding or changing a tool never touches this file.

It runs two ways:

* GUI: installed and enabled by `blender-mcp install`, it listens on
  127.0.0.1:9878 (BLENDER_MCP_PORT overrides) as soon as Blender starts.
* Headless: `blender --background --python blender_mcp.py` runs the same file
  as a script. It binds an ephemeral port, prints `BLENDER_MCP_READY port=N`
  and serves on the main thread until stdin closes.

Wire protocol: one JSON object per line, in both directions, on a connection
that stays open for many requests.

  request   {"id": 1, "command": "batch", "params": {"steps": [...]}}
  progress  {"id": 1, "type": "progress", "progress": 3, "total": 10, "message": "..."}
  result    {"id": 1, "type": "result", "ok": true, "result": ...}
            {"id": 1, "type": "result", "ok": false, "error": "...", "traceback": "..."}

Commands: ping, status, batch, render, screenshot, reload. A batch runs its steps in
one main-thread hop; each step is one of

  {"get": PATH, "props": [PROP, ...]}       props omitted: the value itself
  {"list": PATH, "props": [PROP, ...]}      one dict per collection item
  {"set": PATH, "values": {PROP: VALUE}}
  {"call": PATH, "args": [...], "kwargs": {...}}
  {"op": "mesh.primitive_cube_add", "kwargs": {...}, "context": {...}, "mode": "EDIT"}
  {"exec": CODE}
  {"dir": PATH}                             public names on the object, sorted

PATH is a bpy expression (`bpy.data.objects["Cube"].modifiers`), or `$N` for
step N's result, optionally followed by more (`$0.data.vertices`). PROP is an
attribute chain or subscript (`location`, `inputs["Base Color"].default_value`,
`["godot_type"]`). Structs come back as {"$ref": PATH} and are accepted the
same way in arguments.

The server sends {"type": "hello", ...} first. Any number of clients may be
connected at once: the add-on this replaces, and the Godot bridge evaluated
before it, accepted one, so a second agent session silently stole the
connection from the first.
"""

bl_info = {
    "name": "Blender MCP",
    "author": "17twenty",
    "version": (2, 0, 0),
    "blender": (4, 2, 0),
    "location": "View3D > Sidebar > MCP",
    "description": "Bridge for the blender-mcp Go server",
    "category": "Interface",
}

import array
import base64
import contextlib
import hmac
import io
import json
import linecache
import os
import queue
import re
import secrets
import socket
import sys
import tempfile
import threading
import traceback

import bpy
import mathutils

PROTOCOL = 9
DEFAULT_PORT = 9878
READY_PREFIX = "BLENDER_MCP_READY"

_commands = {}


def command(name):
    def register(fn):
        _commands[name] = fn
        return fn

    return register


class Job:
    """One request in flight. Handlers call progress() so a long render or
    export keeps the caller informed instead of hitting a fixed timeout, which
    is how the old add-on failed anything that took more than 30 seconds."""

    def __init__(self, client, req_id):
        self.client = client
        self.id = req_id

    def progress(self, progress, total=0, message=""):
        self.client.send(
            {
                "id": self.id,
                "type": "progress",
                "progress": progress,
                "total": total,
                "message": message,
            }
        )


class Client:
    def __init__(self, server, conn):
        self.server = server
        self.conn = conn
        self.lock = threading.Lock()
        self.alive = True
        self.authed = False

    def send(self, msg):
        data = _dumps(msg)
        if len(data) > _MAX_REPLY and msg.get("type") == "result" and msg.get("ok"):
            data = _dumps(
                {
                    "id": msg.get("id"),
                    "type": "result",
                    "ok": False,
                    "error": (
                        f"the reply is {len(data) // (1024 * 1024)} MB of JSON, over the "
                        f"{_MAX_REPLY // (1024 * 1024)} MB limit: ask for less (a slice, fewer props), "
                        "use the packed array/nested reads for mesh data, or write it to a file"
                    ),
                }
            )
        data = (data + "\n").encode("utf-8")
        with self.lock:
            if not self.alive:
                return
            try:
                self.conn.sendall(data)
            except OSError:
                self.alive = False

    def serve(self):
        # Nothing about the open file goes out before the client proves it
        # holds the token: the hello says only what is needed to speak.
        self.send(
            {
                "type": "hello",
                "protocol": PROTOCOL,
                "blender": bpy.app.version_string,
                "background": bpy.app.background,
                "auth": "token",
            }
        )
        buf = b""
        try:
            while self.alive:
                chunk = self.conn.recv(65536)
                if not chunk:
                    break
                buf += chunk
                while b"\n" in buf:
                    line, buf = buf.split(b"\n", 1)
                    if line.strip():
                        self._dispatch(line)
        except OSError:
            pass
        finally:
            self.alive = False
            with self.server.clients_lock:
                self.server.clients.discard(self)
            with contextlib.suppress(OSError):
                self.conn.close()

    def _dispatch(self, line):
        try:
            req = json.loads(line)
        except ValueError as e:
            self.send({"type": "result", "ok": False, "error": f"bad JSON: {e}"})
            return
        req_id = req.get("id")
        if not self.authed:
            # The first request must carry the token. Without this, any
            # local process (another user's, a compromised package's) that
            # can reach 127.0.0.1 could run Python in the user's Blender.
            if req.get("command") == "auth" and hmac.compare_digest(str((req.get("params") or {}).get("token", "")), self.server.token):
                self.authed = True
                self.send({"id": req_id, "type": "result", "ok": True, "result": {"file": bpy.data.filepath}})
            else:
                self.send({"id": req_id, "type": "result", "ok": False, "error": "unauthorised: wrong or missing token (see blender-mcp's README, Security)"})
                self.alive = False
                with contextlib.suppress(OSError):
                    self.conn.shutdown(socket.SHUT_RDWR)
            return
        # ping is answered here, off the main thread, so the Go side can tell
        # "Blender is busy rendering" from "Blender is gone".
        if req.get("command") == "ping":
            self.send({"id": req_id, "type": "result", "ok": True, "result": "pong"})
            return
        self.server.work.put((self, req_id, req.get("command", ""), req.get("params") or {}))


def config_dir():
    """Where the GUI token lives. The same directory the Go binary reads:
    Go's os.UserConfigDir() plus "blender-mcp"."""
    if sys.platform == "darwin":
        base = os.path.expanduser("~/Library/Application Support")
    elif sys.platform == "win32":
        base = os.environ.get("APPDATA") or os.path.expanduser("~")
    else:
        base = os.environ.get("XDG_CONFIG_HOME") or os.path.expanduser("~/.config")
    return os.path.join(base, "blender-mcp")


def gui_token():
    """The GUI add-on's token: read from the token file, or created there,
    readable by this user only. Stable across restarts, so a running agent
    reconnects after Blender is reopened."""
    path = os.path.join(config_dir(), "token")
    with contextlib.suppress(OSError):
        with open(path) as f:
            tok = f.read().strip()
        if len(tok) >= 32:
            return tok
    os.makedirs(config_dir(), mode=0o700, exist_ok=True)
    tok = secrets.token_hex(32)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(tok)
    return tok


class Server:
    def __init__(self, port, token):
        if not token:
            raise ValueError("refusing to listen without a token")
        self.token = token
        self.work = queue.Queue()
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind(("127.0.0.1", port))
        self.sock.listen(16)
        self.port = self.sock.getsockname()[1]
        self.running = True
        self.clients = set()
        self.clients_lock = threading.Lock()
        threading.Thread(target=self._accept, daemon=True, name="blender-mcp-accept").start()

    def _accept(self):
        while self.running:
            try:
                conn, _ = self.sock.accept()
            except OSError:
                break
            client = Client(self, conn)
            with self.clients_lock:
                self.clients.add(client)
            threading.Thread(target=client.serve, daemon=True, name="blender-mcp-client").start()

    def stop(self):
        """Stop listening and drop every client. A client left connected to
        a stopped server queues work nobody pumps, so after a reload the Go
        side would hang instead of reconnecting to the new add-on."""
        self.running = False
        with contextlib.suppress(OSError):
            self.sock.close()
        with self.clients_lock:
            clients, self.clients = self.clients, set()
        for c in clients:
            c.alive = False
            with contextlib.suppress(OSError):
                c.conn.shutdown(socket.SHUT_RDWR)

    def run_one(self, item):
        """Run one queued request. Main thread only."""
        client, req_id, name, params = item
        if not client.alive:
            return
        fn = _commands.get(name)
        if fn is None:
            client.send(
                {
                    "id": req_id,
                    "type": "result",
                    "ok": False,
                    "error": f"unknown command {name!r}; available: {sorted(_commands)}",
                }
            )
            return
        try:
            result = fn(params, Job(client, req_id))
            client.send({"id": req_id, "type": "result", "ok": True, "result": result})
        except Exception as e:  # noqa: BLE001 - every failure goes back to the caller
            client.send(
                {
                    "id": req_id,
                    "type": "result",
                    "ok": False,
                    # A StepError already says what failed; its class name
                    # only added noise ahead of an agent's own traceback.
                    "error": str(e) if isinstance(e, StepError) else f"{type(e).__name__}: {e}",
                    "traceback": "" if getattr(e, "quiet", False) else traceback.format_exc(),
                }
            )

    def pump(self):
        """Drain the queue. Registered as a bpy.app.timers callback in the GUI."""
        while True:
            try:
                item = self.work.get_nowait()
            except queue.Empty:
                break
            self.run_one(item)
        return 0.02 if self.running else None


# ---------------------------------------------------------------------------
# Values in and out
# ---------------------------------------------------------------------------

# No list is cut short. A cap of 2000 used to end a list with
# {"$truncated": n}, which no Go tool checked: a 2,450-vertex mesh lost its
# weights, and list_objects in a large scene missed objects. A reply that
# is too big to be useful fails instead, saying how to ask for less.
_MAX_REPLY = 64 * 1024 * 1024
# $N anywhere in a path is step N's result. The Go side writes a "$" inside
# a string literal as \u0024, so a name like "Price$1" is never mistaken.
_STEP_REF = re.compile(r"\$(\d+)")


class _Converted:
    """A value already in JSON form, which _to_json passes through: exec
    converts its result with no depth limit, and the batch must not cut it
    again at its own depth."""

    __slots__ = ("value",)

    def __init__(self, value):
        self.value = value


def _finite(v):
    """v with NaN and infinities as strings. json.dumps writes them as bare
    NaN/Infinity, which is not JSON: Go dropped the whole reply and the call
    hung (`_result = float("nan")` never returned)."""
    if isinstance(v, float) and (v != v or v in (float("inf"), float("-inf"))):
        return str(v)
    if isinstance(v, dict):
        return {k: _finite(x) for k, x in v.items()}
    if isinstance(v, list):
        return [_finite(x) for x in v]
    return v


def _dumps(msg):
    try:
        return json.dumps(msg, default=_jsonable, allow_nan=False)
    except ValueError:
        return json.dumps(_finite(json.loads(json.dumps(msg, default=_jsonable))), allow_nan=False)


def _jsonable(v):
    """json.dumps fallback, for anything _to_json did not convert."""
    return _to_json(v)


def _to_json(v, depth=2):
    """A bpy/mathutils value as JSON. Structs become {"$ref": path}: their
    repr is a bpy expression that evaluates back to the same struct."""
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, _Converted):
        return v.value
    if isinstance(v, float):
        if v != v or v in (float("inf"), float("-inf")):
            return str(v)
        return round(v, 6)
    if isinstance(v, mathutils.Matrix):
        return [[round(x, 6) for x in row] for row in v]
    if isinstance(v, (mathutils.Vector, mathutils.Color, mathutils.Euler, mathutils.Quaternion)):
        return [round(x, 6) for x in v]
    if isinstance(v, bpy.types.bpy_struct):
        ref = {"$ref": repr(v)}
        for key in ("name", "type"):
            val = getattr(v, key, None)
            if isinstance(val, str):
                ref[key] = val
        return ref
    if isinstance(v, (set, frozenset)):
        return sorted(_to_json(x, depth) for x in v)
    if isinstance(v, dict):
        return {str(k): _to_json(x, depth - 1) for k, x in v.items()}
    if hasattr(v, "to_dict"):  # ID properties
        return _to_json(v.to_dict(), depth)
    if hasattr(v, "to_list"):
        return _to_json(v.to_list(), depth)
    if hasattr(v, "__len__") and hasattr(v, "__getitem__"):
        if depth <= 0:
            return {"$len": len(v)}
        return [_to_json(v[i], depth - 1) for i in range(len(v))]
    return str(v)


def _from_json(v, results):
    """Arguments as Python: {"$ref": path} resolves to the struct."""
    if isinstance(v, dict):
        if "$ref" in v:
            return _resolve(v["$ref"], results)
        return {k: _from_json(x, results) for k, x in v.items()}
    if isinstance(v, list):
        return [_from_json(x, results) for x in v]
    return v


_SAFE_BUILTINS = {
    f.__name__: f
    for f in (len, next, getattr, hasattr, isinstance, min, max, sum, abs, round, sorted, list, tuple, dict, set, str, repr, int, float, bool, range, zip, enumerate, any, all)
}


def _namespace(results):
    return {"__builtins__": _SAFE_BUILTINS, "bpy": bpy, "mathutils": mathutils, "_r": results}


def _resolve(path, results):
    path = _STEP_REF.sub(r"_r[\1]", path.strip())
    return eval(path, _namespace(results))  # noqa: S307 - paths come from the local Go server


_PROP_PART = re.compile(r"""\.?([A-Za-z_][A-Za-z0-9_]*)|\[("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|-?[0-9]+)\]""")


def _walk(obj, prop):
    """Follow an attribute/subscript chain, null-safe: a None (or a missing
    key) partway gives None, so `parent.name` reads as null for an object
    with no parent instead of needing an expression."""
    pos = 0
    while pos < len(prop):
        m = _PROP_PART.match(prop, pos)
        if not m or m.end() == pos:
            raise ValueError(f"bad property path {prop!r} at {pos}")
        if obj is None:
            return None
        if m.group(1) is not None:
            obj = getattr(obj, m.group(1))
        else:
            key = eval(m.group(2), {"__builtins__": {}})  # noqa: S307 - a literal key
            try:
                obj = obj[key]
            except (KeyError, IndexError):
                return None
        pos = m.end()
    return obj


def _prop(obj, prop, results):
    """obj.<prop>: an attribute chain and/or literal subscripts, null-safe.
    A leading "=" is an expression over `_o`: the old form, kept only while
    the Go side still has some (internal/server/ratchet_test.go counts them)."""
    if prop.startswith("="):
        ns = _namespace(results)
        ns["_o"] = obj
        return eval(prop[1:], ns)  # noqa: S307
    return _walk(obj, prop)


_SUBSCRIPT_TAIL = re.compile(r"^(.*)\[([^\[\]]+)\]$")


def _set_prop(obj, prop, value, results):
    m = _SUBSCRIPT_TAIL.match(prop)
    if m:
        parent = _prop(obj, m.group(1), results) if m.group(1) else obj
        key = eval(m.group(2), {"__builtins__": {}})  # noqa: S307 - a literal key
        parent[key] = value
        return
    head, _, attr = prop.rpartition(".")
    parent = _prop(obj, head, results) if head else obj
    setattr(parent, attr, value)


# ---------------------------------------------------------------------------
# Commands
# ---------------------------------------------------------------------------


@command("status")
def cmd_status(params, job):
    return {
        "protocol": PROTOCOL,
        "blender": bpy.app.version_string,
        "background": bpy.app.background,
        "file": bpy.data.filepath,
        "dirty": bpy.data.is_dirty,
        "scene": bpy.context.scene.name,
        "mode": bpy.context.mode,
    }


@command("reload")
def cmd_reload(params, job):
    """Reload this add-on from disk, so a newer `blender-mcp install` takes
    effect without restarting Blender (and losing the session). The reload
    runs from a timer, after this reply has gone out: unloading the module
    in the middle of its own command would drop the reply."""
    if bpy.app.background:
        raise RuntimeError("a headless Blender runs the add-on embedded in blender-mcp; there is nothing to reload")
    bpy.app.timers.register(reload_addon, first_interval=0.2)
    return {"scheduled": True, "protocol": PROTOCOL}


def reload_addon():
    """Disable, forget and re-enable this add-on, reading the file again.

    Dropping it from sys.modules is the step that matters: addon_utils.enable
    on a module still in sys.modules reuses the old code, which is why
    toggling the checkbox in Preferences does not pick up a reinstall."""
    import addon_utils

    name = __name__
    addon_utils.disable(name, default_set=False)
    sys.modules.pop(name, None)
    mod = addon_utils.enable(name, default_set=False, persistent=True, handle_error=None)
    if mod is None:
        print(f"[blender-mcp] reload failed: {name} did not re-enable; restart Blender")
    else:
        print(f"[blender-mcp] reloaded add-on, protocol {mod.PROTOCOL}")
    return None


def _view3d():
    """The largest 3D viewport as (window, area, region), or None."""
    if bpy.app.background:
        return None
    best = None
    for window in bpy.context.window_manager.windows:
        for area in window.screen.areas:
            if area.type == "VIEW_3D" and (best is None or area.width * area.height > best[1].width * best[1].height):
                best = (window, area)
    if best is None:
        return None
    window, area = best
    region = next((r for r in area.regions if r.type == "WINDOW"), None)
    return window, area, region


def _how_to_show(obj):
    """The call that makes obj visible. "Unhide it with
    blender_set_visibility" was wrong when a collection hid it: the object
    was not hidden itself, so that call changed nothing."""
    if obj.hide_get() or obj.hide_viewport:
        return f'Unhide it first: blender_set_visibility {{"name": {json.dumps(obj.name)}, "hidden": false, "hide_viewport": false}}'
    mine = set(obj.users_collection)
    fixes = []

    def walk(lc, path, blocked):
        for child in lc.children:
            p = f"{path}.children[{json.dumps(child.name)}]"
            fix = blocked
            if not fix and child.exclude:
                fix = f'blender_set {{"path": {json.dumps(p)}, "values": {{"exclude": false}}}}'
            elif not fix and child.hide_viewport:
                fix = f'blender_set {{"path": {json.dumps(p)}, "values": {{"hide_viewport": false}}}}'
            elif not fix and child.collection.hide_viewport:
                fix = f'blender_set {{"path": {json.dumps(p + ".collection")}, "values": {{"hide_viewport": false}}}}'
            if child.collection in mine and fix and fix not in fixes:
                fixes.append(fix)
            walk(child, p, fix)

    walk(bpy.context.view_layer.layer_collection, "bpy.context.view_layer.layer_collection", None)
    if fixes:
        return "A collection it is in hides it. To show it: " + ", or ".join(fixes)
    return "Neither it nor its collections say why; check local view and the viewport's filters"


def _run_op(step, results):
    module, _, name = step["op"].partition(".")
    op = getattr(getattr(bpy.ops, module), name)
    kwargs = _from_json(step.get("kwargs") or {}, results)
    override = _from_json(step.get("context") or {}, results)
    view = _view3d()
    if view and "area" not in override:
        override.update(window=view[0], area=view[1], region=view[2])
    active = override.get("active_object")
    if active is not None:
        # Ops read the view layer's active object as well as the override.
        bpy.context.view_layer.objects.active = active
        override.setdefault("object", active)
    mode = step.get("mode")
    if mode and active is not None and not active.visible_get():
        # A hidden object cannot enter edit mode, so its operators would act
        # on whatever selection the mesh last had: a "delete selected" after
        # a select that silently did nothing deletes the wrong geometry.
        raise RuntimeError(f"{active.name!r} is hidden, and bpy.ops.{step['op']} needs it visible. {_how_to_show(active)}")
    # No override when there is nothing to override: loading a file inside
    # temp_override frees the window and screen it points at, and every
    # later op then sees a context with no edit_object.
    scope = bpy.context.temp_override(**override) if override else contextlib.nullcontext()
    with scope:
        previous = bpy.context.mode
        reselected = []
        if mode and not previous.startswith(mode):
            # mode_set takes every *selected* mesh into edit mode with the
            # active one, from the view layer's own flags, not the override:
            # edit_mesh "Target" with the user's Cube still selected deleted
            # the Cube's faces too. So the view layer selects exactly the
            # step's objects while in the mode, then gets the user's back.
            keep = override.get("selected_objects") or ([active] if active is not None else None)
            if keep is not None:
                keep = {o.name for o in keep}
                for o in bpy.context.view_layer.objects:
                    if o.select_get() != (o.name in keep):
                        reselected.append((o, o.select_get()))
                        o.select_set(o.name in keep)
            bpy.ops.object.mode_set(mode=mode)
        try:
            result = op(**kwargs)
        except RuntimeError as e:
            if "poll()" not in str(e):
                raise
            # "context is incorrect" alone leaves the caller guessing.
            c = bpy.context
            raise RuntimeError(
                f"{e} (mode {c.mode}, active {getattr(c, 'active_object', None) and c.active_object.name!r}, "
                f"edit object {getattr(c, 'edit_object', None) and c.edit_object.name!r}, area {getattr(c.area, 'type', None)})"
            ) from None
        finally:
            if mode and bpy.context.mode != previous:
                # context.mode says EDIT_MESH where mode_set wants EDIT.
                bpy.ops.object.mode_set(mode="EDIT" if previous.startswith("EDIT") else previous)
            for o, was in reselected:
                with contextlib.suppress(ReferenceError):  # the op may have deleted it
                    o.select_set(was)
    if "CANCELLED" in result:
        raise RuntimeError(f"bpy.ops.{step['op']} was cancelled (wrong context, or nothing to act on)")
    return {"result": sorted(result), "active_object": _to_json(bpy.context.view_layer.objects.active, 0)}


class ExecError(Exception):
    """Agent code that raised. Its message is the whole report (traceback of
    the agent's own lines, then what it printed first), so the batch passes
    it on as it is."""


# Deep enough for any structure an agent builds by hand; the batch's own
# depth (3) cut a list of lists of lists to {"$len": n}.
_EXEC_DEPTH = 64


def _exec(code, results):
    namespace = {"bpy": bpy, "mathutils": mathutils, "_r": results, "__name__": "__blender_mcp__"}
    # Registered so a traceback quotes the agent's lines, not just numbers.
    linecache.cache["<blender-mcp>"] = (len(code), None, code.splitlines(True), "<blender-mcp>")
    out = io.StringIO()
    try:
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            exec(compile(code, "<blender-mcp>", "exec"), namespace)  # noqa: S102
    except SystemExit as e:
        # Not an Exception, so it went past every handler and ended
        # Blender's main loop: a stray exit() in agent code quit the app.
        printed = out.getvalue()
        raise ExecError(
            f"the code called exit({e.code!r}); it was stopped there and Blender keeps running"
            + ("\n\nprinted before the exit:\n" + printed.rstrip() if printed else "")
        ) from None
    except Exception as e:  # noqa: BLE001 - reported to the agent in full
        te = traceback.TracebackException.from_exception(e)
        # Drop this function's frame: the agent's code starts below it.
        te.stack = traceback.StackSummary.from_list([f for f in te.stack if f.filename != __file__])
        report = "".join(te.format()).rstrip()
        printed = out.getvalue()
        if printed:
            # Lost before: an exception threw away everything printed, which
            # is often what explains it.
            report += "\n\nprinted before the error:\n" + printed.rstrip()
        raise ExecError(report) from None
    return {"stdout": out.getvalue(), "result": _Converted(_to_json(namespace.get("_result"), _EXEC_DEPTH))}


def _props(step):
    """A step's props as (key, prop) pairs: a list uses each prop as its own
    key, a dict maps the key to return to the prop that computes it."""
    props = step.get("props") or ["name"]
    return list(props.items()) if isinstance(props, dict) else [(p, p) for p in props]


def _run_step(step, results):
    if "get" in step:
        target = _resolve(step["get"], results)
        if not step.get("props"):
            return target
        return {k: _to_json(_prop(target, p, results), step.get("depth", 2)) for k, p in _props(step)}
    if "list" in step:
        coll = _resolve(step["list"], results)
        props = _props(step)
        return [{k: _to_json(_prop(item, p, results), step.get("depth", 1)) for k, p in props} for item in coll]
    if "set" in step:
        target = _resolve(step["set"], results)
        for prop, value in (step.get("values") or {}).items():
            _set_prop(target, prop, _from_json(value, results), results)
        return None
    if "call" in step:
        fn = _resolve(step["call"], results)
        return fn(*_from_json(step.get("args") or [], results), **_from_json(step.get("kwargs") or {}, results))
    if "op" in step:
        return _run_op(step, results)
    if "array" in step:
        return _array(step, results)
    if "nested" in step:
        return _nested(step, results)
    if "exec" in step:
        return _exec(step["exec"], results)
    if "dir" in step:
        # Public names on an object, for API lookup: bpy.types and each
        # bpy.ops module are not collections, and paths have no builtins.
        return sorted(n for n in dir(_resolve(step["dir"], results)) if not n.startswith("_"))
    raise ValueError(f"unknown step {sorted(step)}")


def _array(step, results):
    """Bulk-read one attribute of every item in a collection with
    foreach_get, as packed little-endian binary: vertex positions, loop
    indices, polygon sizes. It is how geometry reaches Go, where the logic
    that reads it lives, without a JSON number per float (or the list cap)."""
    coll = _resolve(step["array"], results)
    width = int(step.get("width", 1))
    code = {"float": "f", "int": "i", "bool": "b"}[step.get("type", "float")]
    buf = array.array(code, bytes(array.array(code, [0]).itemsize * len(coll) * width))
    coll.foreach_get(step["attr"], buf)
    if sys.byteorder != "little":
        buf.byteswap()
    return {"$array": base64.b64encode(buf.tobytes()).decode("ascii"), "type": step.get("type", "float"), "width": width, "count": len(coll)}


def _packed(values, kind):
    code = {"float": "f", "int": "i"}[kind]
    buf = array.array(code, values)
    if sys.byteorder != "little":
        buf.byteswap()
    return {"$array": base64.b64encode(buf.tobytes()).decode("ascii"), "type": kind, "width": 1, "count": len(buf)}


def _nested(step, results):
    """For every item of a collection, every element of one of its
    sub-collections (each vertex's groups, each mesh's loops): the parent
    index and the named attributes, each as a packed array. It is the
    jagged data foreach_get cannot reach, such as vertex weights, flattened
    for the Go side to count. Packed, like `array`, because a JSON list
    would be cut at _LIST_CAP: a 2450-vertex mesh lost its last weights."""
    coll = _resolve(step["nested"], results)
    sub, attrs = step["sub"], step.get("attrs") or []
    types = step.get("types") or {}
    parent = []
    cols = {a: [] for a in attrs}
    for i, item in enumerate(coll):
        for el in _walk(item, sub) or ():
            parent.append(i)
            for a in attrs:
                cols[a].append(_walk(el, a))
    return {
        "count": len(coll),
        "parent": _packed(parent, "int"),
        "attrs": {a: _packed(v, types.get(a, "float")) for a, v in cols.items()},
    }


class StepError(Exception):
    # quiet: the message already holds the traceback that matters (the
    # agent's own code), and the shim's frames would only bury it.
    quiet = False


@command("batch")
def cmd_batch(params, job):
    """Run steps in order; later steps use earlier results as $N. A failing
    step stops the batch and names itself."""
    results = []  # Python objects, for $N
    out = []  # the same, as JSON
    depth = params.get("depth", 3)
    # Derived data (matrix_world, bound_box, evaluated meshes) is only
    # recomputed when the depsgraph is evaluated. Without this, a step that
    # reads it after a step that moved something sees the old value: a
    # re-parent "kept" a pre-move matrix and snapped the object back.
    stale = True
    # "update": false is for batches of pure writes (keyframe inserts, say)
    # that read nothing derived: the update per step re-evaluated the whole
    # scene (a skinned mesh) after every key, the bulk of a spring bake.
    update = params.get("update", True)
    for i, step in enumerate(params.get("steps") or []):
        try:
            if stale and (update or i == 0):
                bpy.context.view_layer.update()
            r = _run_step(step, results)
            results.append(r)
            # Converted now, not at the end: a later step can free what this
            # one returned (leaving edit mode frees every EditBone), and
            # reading a freed struct returns garbage or crashes Blender.
            out.append(_to_json(r, depth))
            stale = not ("get" in step or "list" in step or "array" in step or "nested" in step or "dir" in step)
        except Exception as e:
            if isinstance(e, ExecError):
                err = StepError(f"the Python code raised:\n{e}")
                err.quiet = True
                raise err from None
            kind = next((k for k in ("get", "list", "set", "call", "op", "array", "nested", "exec", "dir") if k in step), "?")
            what = "code" if kind == "exec" else step.get(kind)
            raise StepError(f"step {i} ({kind} {what}): {type(e).__name__}: {e}") from e
    if params.get("undo") and not bpy.app.background:
        # One Ctrl-Z in the GUI undoes one tool call, not one step of it.
        with contextlib.suppress(Exception):
            bpy.ops.ed.undo_push(message=f"MCP: {params['undo']}")
    return out


def _temp_png(stem):
    fd, path = tempfile.mkstemp(prefix=f"blender-mcp-{stem}-", suffix=".png")
    os.close(fd)
    return path



@command("render")
def cmd_render(params, job):
    """Render the scene camera to a PNG. The Go side reads and scales it.

    A built-in rather than a batch op only for the progress handler: a
    render is the one call long enough to need it."""
    scene = bpy.context.scene
    if params.get("camera"):
        cam = bpy.data.objects.get(params["camera"])
        if cam is None:
            raise ValueError(f"camera {params['camera']!r} not found")
        scene.camera = cam
    if scene.camera is None:
        raise ValueError("the scene has no camera; add one or name one with `camera`")
    path = params.get("path") or _temp_png("render")
    r = scene.render
    saved = (r.engine, r.resolution_percentage, r.filepath, r.image_settings.file_format)
    if params.get("engine"):
        r.engine = params["engine"].upper()
    if params.get("resolution_percentage"):
        r.resolution_percentage = int(params["resolution_percentage"])
    r.filepath = path
    r.image_settings.file_format = "PNG"

    def on_stats(*args):
        # The stats line arrives as a str argument; which position has
        # varied between Blender versions, so take the first str.
        msg = next((a for a in args if isinstance(a, str)), "")
        job.progress(0, 0, msg[:200])

    bpy.app.handlers.render_stats.append(on_stats)
    try:
        bpy.ops.render.render(write_still=True)
    finally:
        bpy.app.handlers.render_stats.remove(on_stats)
        r.engine, r.resolution_percentage, r.filepath, r.image_settings.file_format = saved
    return {"path": path, "engine": params.get("engine") or saved[0]}


@command("screenshot")
def cmd_screenshot(params, job):
    """Screenshot the largest 3D viewport. GUI only: a background Blender has
    no windows, so the Go side falls back to a Workbench render there.

    A viewport's area has no bpy path, so a step cannot reach it: shading and
    view are set here, before the shot, and both stay as set (the user sees
    what the agent saw)."""
    view = _view3d()
    if view is None:
        raise RuntimeError("no 3D viewport (Blender is headless, or none is open); use render")
    window, area, region = view
    space = area.spaces.active
    if params.get("shading"):
        space.shading.type = params["shading"].upper()
    with bpy.context.temp_override(window=window, area=area, region=region):
        v = (params.get("view") or "").upper()
        if v == "CAMERA":
            if space.region_3d.view_perspective != "CAMERA":
                bpy.ops.view3d.view_camera()
        elif v in ("FRONT", "BACK", "LEFT", "RIGHT", "TOP", "BOTTOM"):
            bpy.ops.view3d.view_axis(type=v)
        elif v == "ALL":
            bpy.ops.view3d.view_all()
        elif v == "SELECTED":
            bpy.ops.view3d.view_selected()
        elif v:
            raise ValueError(f"view {v!r}: want CAMERA, FRONT, BACK, LEFT, RIGHT, TOP, BOTTOM, ALL or SELECTED")
        # No wm.redraw_timer first: measured in 5.2, it makes the next
        # screenshot_area write a 1x1 image. The screenshot draws the
        # region itself, so a view change just made is already in it.
        path = _temp_png("viewport")
        bpy.ops.screen.screenshot_area(filepath=path)
    return {"path": path, "width": area.width, "height": area.height}


# ---------------------------------------------------------------------------
# GUI add-on
# ---------------------------------------------------------------------------

_server = None


def _port():
    return int(os.environ.get("BLENDER_MCP_PORT", DEFAULT_PORT))


def _start():
    global _server
    if _server is not None:
        return None
    try:
        _server = Server(_port(), gui_token())
    except (OSError, ValueError) as e:
        print(f"[blender-mcp] cannot listen on 127.0.0.1:{_port()}: {e}")
        return None
    bpy.app.timers.register(_server.pump, persistent=True)
    print(f"[blender-mcp] listening on 127.0.0.1:{_server.port}")
    return None


def _stop():
    global _server
    if _server is None:
        return
    _server.stop()
    if bpy.app.timers.is_registered(_server.pump):
        bpy.app.timers.unregister(_server.pump)
    _server = None


class BLENDER_MCP_OT_toggle(bpy.types.Operator):
    bl_idname = "blender_mcp.toggle"
    bl_label = "Start/Stop MCP bridge"

    def execute(self, context):
        if _server is None:
            _start()
        else:
            _stop()
        return {"FINISHED"}


class BLENDER_MCP_PT_panel(bpy.types.Panel):
    bl_label = "MCP"
    bl_idname = "BLENDER_MCP_PT_panel"
    bl_space_type = "VIEW_3D"
    bl_region_type = "UI"
    bl_category = "MCP"

    def draw(self, context):
        running = _server is not None
        self.layout.label(
            text=f"Listening on {_server.port}" if running else "Stopped",
            icon="CHECKMARK" if running else "X",
        )
        self.layout.operator("blender_mcp.toggle", text="Stop" if running else "Start")


_classes = (BLENDER_MCP_OT_toggle, BLENDER_MCP_PT_panel)


def register():
    for cls in _classes:
        bpy.utils.register_class(cls)
    # A headless Blender started by blender-mcp loads user preferences, so
    # this add-on registers there too; the GUI port belongs to the GUI.
    if bpy.app.background:
        return
    # Deferred: register() runs while Blender is still loading preferences.
    bpy.app.timers.register(_start, first_interval=0.1, persistent=True)


def unregister():
    _stop()
    for cls in reversed(_classes):
        bpy.utils.unregister_class(cls)


# ---------------------------------------------------------------------------
# Headless entry point
# ---------------------------------------------------------------------------


def _watch_stdin(fd):
    """Exit when the Go process that launched us goes away, even if it was
    killed without a chance to stop us: its end of our stdin closes.

    fd is a duplicate of stdin read raw. Reading sys.stdin.buffer held its
    lock for good, so agent code calling exit() (which closes sys.stdin
    first) waited on that lock forever and the call hung."""
    with contextlib.suppress(Exception):
        while os.read(fd, 4096):
            pass
    os._exit(0)


def run_headless():
    # The launching Go process picks the token and passes it here; it never
    # touches disk, so each headless Blender has its own.
    server = Server(int(os.environ.get("BLENDER_MCP_PORT", "0")), os.environ.get("BLENDER_MCP_TOKEN", ""))
    threading.Thread(target=_watch_stdin, args=(os.dup(sys.stdin.fileno()),), daemon=True, name="blender-mcp-stdin").start()
    print(f"{READY_PREFIX} port={server.port}", flush=True)
    while True:
        try:
            item = server.work.get(timeout=0.5)
        except queue.Empty:
            continue
        server.run_one(item)


if __name__ == "__main__":
    run_headless()
