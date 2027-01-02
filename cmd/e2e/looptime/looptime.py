#!/usr/bin/env python3
"""Measures how long a developer waits for axe: from the start of a preview to an edit on the screen
and to the preview of another screen.

Compares one or more axe binaries on copies of a generated project, in alternating order, and checks
after each step that the simulator shows the edit. Every command that axe runs is recorded, so the
result also says where the time goes.

  looptime.py --axe before=/path/to/old/bin --axe after=/path/to/new/bin --rounds 5

Each --axe names a folder with axe, axe-parser and axe-index-reader, all of them from a version after 0.0.18, whose
serve did not speak HTTP yet (--steps without serve and screen-... works with older ones). Simulators and caches go to
$HOME/Library like those of axe always do, so set HOME to a separate (short) path. Needs Xcode and
idb_companion. Writes looptime.json, the logs of axe and the traces to --out.
"""

import argparse
import base64
import copy
import json
import os
import pathlib
import queue
import re
import shutil
import signal
import statistics
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

HERE = pathlib.Path(__file__).resolve().parent
SAMPLE = HERE.parent / "testdata" / "HogeApp"
TRACED = ["xcodebuild", "xcrun", "codesign", "cp", "git", "idb_companion"]
COLORS = [(1, 1, 0), (0, 0, 1), (1, 0, 1), (0, 1, 1), (0, 1, 0), (1, 0, 0)]

LAUNCHED = " for changes (Enter to cycle previews"
RELOADED = "Preview hot-reloaded."
DEP_RELOADED = "Preview incrementally reloaded."
REBUILT = "Preview rebuilt and relaunched."
FAILURES = ["Rebuild error", "Hot-reload error", "Error:", "Preview failed"]


def swift_color(c):
    return "Color(red: %d, green: %d, blue: %d)" % c


# --- The project ---------------------------------------------------------------------------------

# Black, which is none of COLORS, so that no picture of HogeView passes for it.
OTHER_VIEW = """import HogeUI
import SwiftUI

struct MofuView: View {
    var body: some View {
        VStack(spacing: 0) {
            Color(red: 0, green: 0, blue: 0)
            FugaView()
        }
        .ignoresSafeArea()
    }
}

#Preview {
    MofuView()
}
"""

GENERATED_VIEW = """import SwiftUI

struct Piyo{i}Model: Identifiable, Hashable {{
    var id = {i}
    var title = "piyo {i}"
    var tags: [String] = ["a", "b"]
    var summary: String {{ tags.map {{ $0.uppercased() }}.joined(separator: ", ") + title }}
}}

{access}struct Piyo{i}View: View {{
    @State private var isOn = false
    @State private var model = Piyo{i}Model()
    {access}init() {{}}

    {access}var body: some View {{
        VStack(alignment: .leading, spacing: 8) {{
            header
            ForEach(0..<3) {{ row($0) }}
            Toggle("Enabled", isOn: $isOn).padding(.horizontal)
{children}
        }}
        .padding()
        .background(isOn ? Color.blue.opacity(0.1) : Color.clear)
    }}

    private var header: some View {{
        HStack {{
            Image(systemName: isOn ? "star.fill" : "star")
            Text(model.title).font(.headline)
            Spacer()
            Text(model.summary).foregroundStyle(.secondary)
        }}
    }}

    private func row(_ index: Int) -> some View {{
        HStack {{
            Text("Row \\(index)")
            Spacer()
            Button("Tap") {{ model.tags.append("\\(index)") }}
        }}
    }}
}}
"""


def make_project(folder, name, views, modules):
    """Copies HogeApp and adds views to the app and modules with ten views each to its package."""
    shutil.copytree(SAMPLE, folder)
    pbxproj = folder / "HogeApp.xcodeproj" / "project.pbxproj"
    text = pbxproj.read_text()
    assert "com.example.HogeApp;" in text
    # Projects share a simulator, where each needs an app of its own.
    pbxproj.write_text(text.replace("com.example.HogeApp;", "com.example.HogeApp.%s;" % name))

    def write_views(target, indices, last, access=""):
        target.mkdir(parents=True)
        for i in indices:
            # A tree, so that dependencies have dependencies.
            children = [3 * i + k for k in (1, 2, 3) if 3 * i + k < last] if not access else []
            lines = "\n".join("            if isOn { Piyo%dView() }" % c for c in children)
            (target / ("Piyo%dView.swift" % i)).write_text(
                GENERATED_VIEW.format(i=i, children=lines, access=access))

    (folder / "HogeApp" / "MofuView.swift").write_text(OTHER_VIEW)
    if views:
        write_views(folder / "HogeApp" / "Generated", range(views), views)
        source = folder / "HogeApp" / "HogeView.swift"
        uses = "\n".join("            Piyo%dView()" % i for i in range(min(views, 8)))
        source.write_text(source.read_text() + "\nstruct HogePieces: View {\n    var body: some View {\n"
                          "        VStack {\n%s\n        }\n    }\n}\n" % uses)
    if modules:
        names = ["Puyo%d" % m for m in range(modules)]
        for m, module in enumerate(names):
            first = 10000 + 10 * m
            write_views(folder / "Packages" / "HogeUI" / "Sources" / module, range(first, first + 10), 0, "public ")
        package = folder / "Packages" / "HogeUI" / "Package.swift"
        old = '[.target(name: "HogeUI", dependencies: ["HogeC"])]'
        text = package.read_text()
        assert old in text
        dependencies = ", ".join('"%s"' % n for n in ["HogeC"] + names)
        targets = ", ".join('.target(name: "%s")' % n for n in names)
        package.write_text(text.replace(old, '[.target(name: "HogeUI", dependencies: [%s]), %s]' % (dependencies, targets)))
    run(["git", "init", "-q", str(folder)])
    run(["git", "-C", str(folder), "add", "-A"])
    return folder


class Source:
    """A source file with a color, which the steps change."""

    def __init__(self, path, body):
        self.path, self.body, self.template = path, body, path.read_text()
        found = re.search(r"Color\(red: \d, green: \d, blue: \d\)", self.template)
        self.old = found.group(0)
        self.color = tuple(int(d) for d in re.findall(r"\d", self.old))
        self.extra = ""  # a stored property

    def write(self, color=None, extra=None):
        self.color = color or self.color
        self.extra = self.extra if extra is None else extra
        text = self.template.replace(self.old, swift_color(self.color), 1)
        if self.extra:
            text = text.replace(self.body, "    " + self.extra + "\n" + self.body, 1)
        temporary = self.path.with_suffix(".tmp")
        temporary.write_text(text)
        os.replace(temporary, self.path)  # like editors do, so that axe never reads half of it

    def next_color(self, other=None):
        following = COLORS[(COLORS.index(self.color) + 1) % len(COLORS)]
        return following


# --- Running axe ---------------------------------------------------------------------------------

def run(args, **kwargs):
    done = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=kwargs.pop("timeout", 120), **kwargs)
    if done.returncode:
        raise RuntimeError("%s failed (%d)\n%s%s" % (args, done.returncode, done.stdout.decode(), done.stderr.decode()))
    return done.stdout


class Variant:
    def __init__(self, name, binaries, work, args):
        self.name = name
        self.bin = work / ("bin-" + name)
        (self.bin / "real").mkdir(parents=True)
        shutil.copy2(pathlib.Path(binaries) / "axe", self.bin / "axe")
        for tool in ["axe-parser", "axe-index-reader"]:
            shutil.copy2(pathlib.Path(binaries) / tool, self.bin / "real" / tool)
            shutil.copy2(work / "shim", self.bin / tool)
        self.trace = work / ("trace-" + name)
        self.environment = dict(os.environ, PATH="%s:%s" % (work / "shims", os.environ["PATH"]), LOOPTIME_TRACE=str(self.trace))
        self.environment.pop("CI", None)  # axe reuses nothing there
        self.use(make_project(work / name, name, args.views, args.modules))

    def use(self, project):
        self.project = project
        body = "    var body: some View {\n        VStack(spacing: 0) {\n"
        self.view = Source(project / "HogeApp" / "HogeView.swift", body)
        self.other = Source(project / "HogeApp" / "MofuView.swift", body)
        self.dependency = Source(project / "Packages/HogeUI/Sources/HogeUI/FugaView.swift", "    public var body: some View {\n")
        self.flags = ["--project", str(project / "HogeApp.xcodeproj"), "--scheme", "HogeApp"]

    def command(self, *args):
        return [str(self.bin / "axe"), "preview", *args]


class Process:
    """A running axe, whose lines are stamped with the time at which they arrive."""

    def __init__(self, args, variant, log, stdin=None, stdout=None):
        self.log, self.lines, self.seen = open(log, "w"), queue.Queue(), []
        self.start = time.time()
        self.process = subprocess.Popen(args, env=variant.environment, cwd=variant.project, stdin=stdin or subprocess.PIPE,
                                        stdout=stdout or subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
        self.readers = [threading.Thread(target=self.read, args=(pipe,), daemon=True)
                        for pipe in (self.process.stdout, self.process.stderr) if pipe]
        for reader in self.readers:
            reader.start()

    def read(self, pipe):
        for raw in pipe:
            at, line = time.time(), raw.decode(errors="replace").rstrip("\n")
            if '"jpeg"' not in line and line not in ("", "event: frame"):
                self.log.write("%.3f %s\n" % (at - self.start, line))
                self.log.flush()
            self.lines.put((at, line))
        self.lines.put((time.time(), None))

    def wait_for(self, want, timeout):
        """Returns when a line with want arrives, or one that want accepts. Any sign of a failure before it is an error."""
        found = want if callable(want) else lambda line: want in line
        deadline = time.time() + timeout
        while True:
            try:
                at, line = self.lines.get(timeout=max(0.01, deadline - time.time()))
            except queue.Empty:
                raise RuntimeError("no %r within %d s, see %s" % (want, timeout, self.log.name))
            if line is None:
                raise RuntimeError("axe ended before %r, see %s" % (want, self.log.name))
            if found(line):
                return at
            if any(f in line for f in FAILURES):
                raise RuntimeError("%r before %r, see %s" % (line[:300], want, self.log.name))

    def stop(self):
        if self.process.poll() is None:
            self.process.send_signal(signal.SIGINT)
        try:
            self.process.wait(60)
        except subprocess.TimeoutExpired:
            os.killpg(self.process.pid, signal.SIGKILL)
            raise RuntimeError("axe did not stop, see %s" % self.log.name)
        for reader in self.readers:
            reader.join(5)
        self.log.close()


# --- The simulator -------------------------------------------------------------------------------

class Simulator:
    def __init__(self, axe, name_part):
        self.set = pathlib.Path(os.environ["HOME"]) / "Library/Developer/axe/Simulator Devices"
        self.others = set(self.devices()) if self.set.exists() else set()  # not ours to delete
        available = json.loads(run([axe, "preview", "simulator", "list", "--available", "--json"]))
        device = next(d for d in available if name_part in d["name"])
        self.type, self.runtime = device["identifier"], device["runtimes"][-1]["identifier"]
        added = json.loads(run([axe, "preview", "simulator", "add", "--device-type", self.type, "--runtime", self.runtime, "--json"]))
        self.udid = added["udid"]
        self.extra = set()  # added by axe for a second preview
        self.description = "%s, %s" % (device["name"], device["runtimes"][-1]["name"])
        self.simctl("bootstatus", self.udid, "-b", timeout=900)  # the first boot sets it up
        self.settle()

    def simctl(self, *args, **kwargs):
        return run(["xcrun", "simctl", "--set", str(self.set), *args], **kwargs)

    def devices(self):
        runtimes = json.loads(self.simctl("list", "devices", "--json"))["devices"].values()
        return [device["udid"] for runtime in runtimes for device in runtime]

    @staticmethod
    def settle(seconds=300):
        """Waits until the Mac is mostly idle. A simulator goes on starting services for a minute or more after
        its boot and uses all cores for it, which would slow down whatever is measured next."""
        deadline, calm = time.time() + seconds, 0
        while calm < 2 and time.time() < deadline:
            usage = run(["top", "-l", "2", "-n", "0", "-s", "2"]).decode()
            calm = calm + 1 if float(re.findall(r"([\d.]+)% idle", usage)[-1]) >= 70 else 0
        if calm < 2:
            print("the Mac is still busy after %d s, so the next times can be too long" % seconds, flush=True)

    def shutdown(self, udid=None):
        try:
            self.simctl("shutdown", udid or self.udid)
        except RuntimeError as error:
            if "current state: Shutdown" not in str(error):
                raise

    def colors(self, udid, picture):
        self.simctl("io", udid, "screenshot", str(picture))
        return self.colors_of(picture)

    @staticmethod
    def colors_of(picture):
        """Returns the colors in the middle of the upper and the lower half of the picture."""
        small = picture.with_suffix(".bmp")
        run(["sips", "-s", "format", "bmp", "-z", "8", "8", str(picture), "--out", str(small)])
        data = small.read_bytes()
        small.unlink()
        offset, = struct.unpack_from("<I", data, 10)
        width, height, _, bits = struct.unpack_from("<iiHH", data, 18)
        stride = (width * bits // 8 + 3) & ~3

        def pixel(row):
            row = height - 1 - row if height > 0 else row
            b, g, r = data[offset + row * stride + width // 2 * (bits // 8):][:3]
            return tuple(1 if v > 190 else 0 if v < 130 else -1 for v in (r, g, b))
        return pixel(2), pixel(5)

    def expect(self, udid, variant, picture, source=None, seconds=20):
        want, deadline = ((source or variant.view).color, variant.dependency.color), time.time() + seconds
        while True:
            got = self.colors(udid, picture)
            if got == want:
                return
            if time.time() > deadline:
                raise RuntimeError("the screen shows %s, want %s, see %s" % (got, want, picture))
            time.sleep(0.3)


# --- Steps ---------------------------------------------------------------------------------------

class Recorder:
    def __init__(self, out):
        self.out, self.samples = out, []

    def add(self, variant, step, start, end, warmup):
        commands = []
        if variant.trace.exists():
            for line in variant.trace.read_text().splitlines():
                began, ended, status, *command = line.split("\t")
                if start - 0.001 <= float(began) <= end:
                    commands.append({"at": round(float(began) - start, 3), "took": round(float(ended) - float(began), 3),
                                     "status": int(status), "command": command})
        commands.sort(key=lambda c: c["at"])
        self.samples.append({"variant": variant.name, "step": step, "seconds": round(end - start, 3), "warmup": warmup,
                             "load": round(os.getloadavg()[0], 1), "commands": commands})
        print("%-10s %-22s %7.2f s%s" % (variant.name, step, end - start, "  (warm-up)" if warmup else ""), flush=True)


def watch(variant, simulator, recorder, step, log, flags=(), warmup=False, source=None, since=None):
    source = source or variant.view
    axe = Process(variant.command("watch", str(source.path), *variant.flags, "--device", simulator.udid, "--headless", "-v", *flags), variant, log)
    try:
        end = axe.wait_for(LAUNCHED, 1200)
        recorder.add(variant, step, since or axe.start, end, warmup)
        simulator.expect(simulator.udid, variant, log.with_suffix(".png"), source)
    except BaseException:
        axe.stop()
        raise
    return axe


def edit(axe, variant, simulator, recorder, step, source, want, picture, timeout=900, warmup=False, **change):
    time.sleep(1)  # the edit of a human never comes right after the last reload
    start = time.time()
    source.write(**change)
    recorder.add(variant, step, start, axe.wait_for(want, timeout), warmup)
    simulator.expect(simulator.udid, variant, picture)


def round_of(variant, simulator, recorder, number, args):
    warmup = number == 0
    log = lambda name: recorder.out / ("%s-%d-%s.log" % (variant.name, number, name))  # noqa: E731
    # The start builds the project, which the other steps rely on.
    wanted = lambda name: name in args.steps or warmup and name == "start"  # noqa: E731

    if wanted("start-cold-simulator"):
        simulator.shutdown()
        watch(variant, simulator, recorder, "start-cold-simulator", log("cold"), warmup=warmup).stop()
        simulator.settle()
    if wanted("start-cold-after-edit"):
        simulator.shutdown()
        variant.view.write(color=variant.view.next_color())
        watch(variant, simulator, recorder, "start-cold-after-edit", log("cold-edit"), warmup=warmup).stop()
        simulator.settle()
    if wanted("first"):
        # A fresh copy, so that nothing of the app is built yet. Its packages are in the project.
        fresh = copy.copy(variant)
        folder = variant.project.with_name("%s-first-%d" % (variant.name, number))
        fresh.use(make_project(folder, folder.name, args.views, args.modules))
        watch(fresh, simulator, recorder, "first", log("first"), warmup=warmup).stop()
        shutil.rmtree(folder)
    if wanted("start"):
        watch(variant, simulator, recorder, "start", log("start"), warmup=warmup).stop()
    if wanted("start-reuse-build"):
        watch(variant, simulator, recorder, "start-reuse-build", log("reuse"), ["--reuse-build"], warmup=warmup).stop()
    if any(map(wanted, ("start-after-edit", "edit", "edit-dependency", "structure"))):
        variant.view.write(color=variant.view.next_color())
        axe = watch(variant, simulator, recorder, "start-after-edit", log("edit"), warmup=warmup)
        try:
            for i in range(args.edits if wanted("edit") else 0):
                edit(axe, variant, simulator, recorder, "edit", variant.view, RELOADED, log("edit%d" % i).with_suffix(".png"),
                     color=variant.view.next_color(), warmup=warmup)
            if wanted("edit-dependency"):
                edit(axe, variant, simulator, recorder, "edit-dependency-first", variant.dependency, DEP_RELOADED,
                     log("dependency").with_suffix(".png"), color=variant.dependency.next_color(), warmup=warmup)
                edit(axe, variant, simulator, recorder, "edit-dependency", variant.dependency, RELOADED,
                     log("dependency").with_suffix(".png"), color=variant.dependency.next_color(), warmup=warmup)
            for i in range(args.structures if wanted("structure") else 0):
                extra = "" if variant.view.extra else "@State private var fuga = 0"
                edit(axe, variant, simulator, recorder, "structure", variant.view, REBUILT, log("structure%d" % i).with_suffix(".png"),
                     color=variant.view.next_color(), extra=extra, warmup=warmup)
        finally:
            axe.stop()
    for step, flags in [("oneshot", []), ("oneshot-reuse-build", ["--reuse-build"]), ("oneshot-after-edit", [])]:
        if wanted(step):
            if step == "oneshot-after-edit":
                variant.view.write(color=variant.view.next_color())
            picture = log(step).with_suffix(".png")
            with open(picture, "wb") as out:
                axe = Process(variant.command(str(variant.view.path), *variant.flags, "--device", simulator.udid, "-v", *flags), variant, log(step), stdout=out)
                status = axe.process.wait(1200)
            end = time.time()
            axe.stop()
            if status or Simulator.colors_of(picture) != (variant.view.color, variant.dependency.color):
                raise RuntimeError("oneshot failed or shows an old view, see %s" % log(step))
            recorder.add(variant, step, axe.start, end, warmup)
    if wanted("screen-restart"):
        # What a user of watch does: stop it and start it with the other file.
        axe = watch(variant, simulator, recorder, "start-for-screen", log("screen-before"), warmup=True)
        since = time.time()
        axe.stop()
        watch(variant, simulator, recorder, "screen-restart", log("screen-restart"), warmup=warmup, source=variant.other, since=since).stop()
    if any(map(wanted, ("serve", "screen-switch", "screen-clear-add", "screen-add"))):
        serve(variant, simulator, recorder, log("serve"), warmup, wanted)
    if wanted("report-after-edit"):
        # One turn of the skills: they start a report after each edit.
        variant.view.write(color=variant.view.next_color())
        picture = log("report").with_suffix(".png")
        axe = Process(variant.command("report", str(variant.view.path), *variant.flags, "--device", simulator.udid, "-v", "--output", str(picture)), variant, log("report"))
        status = axe.process.wait(1200)
        end = time.time()
        axe.stop()
        if status or Simulator.colors_of(picture) != (variant.view.color, variant.dependency.color):
            raise RuntimeError("report failed or shows an old view, see %s" % log("report"))
        recorder.add(variant, "report-after-edit", axe.start, end, warmup)
        # It has shut the simulator down.
        watch(variant, simulator, recorder, "start-after-report", log("after-report"), warmup=True).stop()
        simulator.settle()


class Served:
    """axe preview serve, as the VS Code extension uses it."""

    def __init__(self, variant, simulator, log):
        self.variant, self.simulator, self.log = variant, simulator, log
        self.axe = Process(variant.command("serve", *variant.flags, "-v"), variant, log)
        self.url = None

        def is_hello(line):
            if line.startswith('{"hello"'):
                self.url = json.loads(line)["hello"]["url"]
            return self.url is not None
        try:
            self.axe.wait_for(is_hello, 60)
            # With an answer that does not end, read like the output of axe.
            self.events = urllib.request.urlopen(self.url + "events?owner=true", timeout=1200)
        except Exception:
            self.axe.stop()
            raise
        self.axe.readers.append(threading.Thread(target=self.axe.read, args=(self.events,), daemon=True))
        self.axe.readers[-1].start()

    def request(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        with urllib.request.urlopen(urllib.request.Request(self.url + path, data, method=method), timeout=60) as answer:
            return json.loads(answer.read() or "null")

    def add(self, source):
        """Returns the ID of a new preview."""
        return self.request("POST", "previews", {
            "file": str(source.path), "deviceType": self.simulator.type, "runtime": self.simulator.runtime})["id"]

    def show(self, preview, source):
        self.request("PATCH", "previews/" + preview, {"file": str(source.path)})

    def remove(self, preview):
        self.request("DELETE", "previews/" + preview)

    def wait_for_picture(self, preview, source, timeout=1200):
        """Returns when the first picture that shows source arrives. Pictures before it can show another view."""
        picture = self.log.with_suffix(".jpg")

        def shows(line):
            if not line.startswith("data: "):
                return False
            event = json.loads(line[len("data: "):])
            for state in event.get("previews", []):
                if state["id"] == preview and state["phase"] in ("stopped", "build_failed"):
                    raise RuntimeError("no preview of %s: %s, see %s" % (source.path.name, state, self.log))
            if event.get("id") != preview or "jpeg" not in event:
                return False
            picture.write_bytes(base64.b64decode(event["jpeg"]))
            return Simulator.colors_of(picture) == (source.color, self.variant.dependency.color)
        return self.axe.wait_for(shows, timeout)

    def stop(self):
        self.axe.stop()


def serve(variant, simulator, recorder, log, warmup, wanted):
    """Starts a preview and goes on to another screen in each way that the protocol has for it."""
    served = Served(variant, simulator, log)
    try:
        first = served.add(variant.view)
        recorder.add(variant, "serve", served.axe.start, served.wait_for_picture(first, variant.view), warmup)
        if wanted("screen-switch"):
            # "Clear & Add" in VS Code, and the menu of files on the page.
            for source in (variant.other, variant.view):
                time.sleep(1)
                start = time.time()
                served.show(first, source)
                recorder.add(variant, "screen-switch", start, served.wait_for_picture(first, source), warmup)
        if wanted("screen-clear-add"):
            # A preview that ends and another one right after it.
            time.sleep(1)
            start = time.time()
            served.remove(first)
            second = served.add(variant.other)
            recorder.add(variant, "screen-clear-add", start, served.wait_for_picture(second, variant.other), warmup)
            served.remove(second)
            served.wait_for_picture(served.add(variant.view), variant.view)
        if wanted("screen-add"):
            # The first one goes on, so this one gets a simulator of its own, which has to boot.
            time.sleep(1)
            before = set(simulator.devices())
            start = time.time()
            recorder.add(variant, "screen-add", start, served.wait_for_picture(served.add(variant.other), variant.other), warmup)
            simulator.extra |= set(simulator.devices()) - before
    finally:
        served.stop()
    if wanted("screen-add"):
        for udid in simulator.extra:
            simulator.shutdown(udid)
        simulator.settle()


# --- Result --------------------------------------------------------------------------------------

def label(command):
    """Groups commands by what they do: the tool and its subcommand."""
    words = [w for w in command if not w.startswith("/")]
    if words[0] == "xcrun" and len(words) > 1:
        words = words[1:]
    if words[0] == "simctl":
        words = [w for w in words if w != "--set"]
    if words[0] in ("--sdk", "swiftc", "clang", "codesign", "cp", "git"):
        return words[0].replace("--sdk", "xcrun --show-sdk-path")
    return " ".join(words[:2])


def report(samples, names):
    lines = []
    for step in dict.fromkeys(s["step"] for s in samples):
        for name in names:
            mine = [s for s in samples if s["step"] == step and s["variant"] == name and not s["warmup"]]
            if not mine:
                continue
            seconds = sorted(s["seconds"] for s in mine)
            lines.append("%-22s %-10s median %6.2f s  range %6.2f to %6.2f  n=%d  load %.0f to %.0f" % (
                step, name, statistics.median(seconds), seconds[0], seconds[-1], len(seconds),
                min(s["load"] for s in mine), max(s["load"] for s in mine)))
            # The sample in the middle, as a timeline.
            middle = sorted(mine, key=lambda s: s["seconds"])[len(mine) // 2]
            for c in middle["commands"]:
                if c["took"] >= 0.02 or c["status"]:
                    lines.append("    %6.2f +%5.2f  %s%s" % (c["at"], c["took"], label(c["command"]), "  exit %d" % c["status"] if c["status"] else ""))
    return "\n".join(lines)


STEPS = ["start", "start-reuse-build", "start-after-edit", "edit", "edit-dependency", "structure", "oneshot", "oneshot-reuse-build", "serve",
         "start-cold-simulator", "start-cold-after-edit"]
# The way from the first preview to the one of another screen.
JOURNEY = ["first", "oneshot-after-edit", "report-after-edit", "screen-restart", "screen-switch", "screen-clear-add", "screen-add"]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--axe", action="append", required=True, metavar="NAME=FOLDER")
    parser.add_argument("--out", type=pathlib.Path, default=pathlib.Path(".output/looptime"))
    parser.add_argument("--rounds", type=int, default=5, help="after one more to warm up")
    parser.add_argument("--edits", type=int, default=3, help="per round")
    parser.add_argument("--structures", type=int, default=2, help="per round")
    parser.add_argument("--views", type=int, default=200, help="files to add to the app")
    parser.add_argument("--modules", type=int, default=10, help="modules with ten files each to add to its package")
    parser.add_argument("--device", default="iPhone 17 Pro")
    parser.add_argument("--steps", type=lambda s: s.split(","), default=STEPS,
                        help="default: %s; also: %s" % (",".join(STEPS), ",".join(JOURNEY)))
    args = parser.parse_args()
    unknown = set(args.steps) - set(STEPS + JOURNEY)
    if unknown:
        parser.error("unknown steps: %s" % ", ".join(unknown))

    args.out = args.out.resolve()
    args.out.mkdir(parents=True, exist_ok=True)
    work = pathlib.Path(tempfile.mkdtemp(prefix="looptime-", dir=os.environ["HOME"])).resolve()
    shims = work / "shims"
    shims.mkdir()
    run(["xcrun", "clang", "-O2", "-Wall", "-o", str(work / "shim"), str(HERE / "shim.c")])
    for tool in TRACED:
        shutil.copy2(work / "shim", shims / tool)

    variants = [Variant(*a.split("=", 1), work, args) for a in args.axe]
    recorder = Recorder(args.out)
    simulator = None
    failure = None
    try:
        simulator = Simulator(str(variants[0].bin / "axe"), args.device)
        print("simulator: %s" % simulator.description, flush=True)
        for number in range(args.rounds + 1):
            for variant in variants if number % 2 else variants[::-1]:
                round_of(variant, simulator, recorder, number, args)
    except (RuntimeError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        failure = error
    finally:
        (args.out / "looptime.json").write_text(json.dumps(recorder.samples, indent=1))
        if simulator:
            for udid in set(simulator.devices()) - simulator.others:
                simulator.shutdown(udid)
                simulator.simctl("delete", udid)
        shutil.rmtree(work, ignore_errors=True)
    text = report(recorder.samples, [v.name for v in variants])
    (args.out / "looptime.txt").write_text(text + "\n")
    print("\n" + text)
    if failure:
        sys.exit("\nfailed: %s" % failure)


if __name__ == "__main__":
    main()
