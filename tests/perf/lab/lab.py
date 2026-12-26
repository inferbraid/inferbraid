"""Read local inventory or launch a bounded three-container wiring check."""
import argparse
import json
import os
import platform
import subprocess
import time
import uuid
from contextlib import contextmanager
from pathlib import Path

ROLES = ("model", "dut", "load")
GIB = 1 << 30


def inventory(role):
    if platform.system() != "Linux":
        raise RuntimeError("run directly on the designated Linux host")
    root = Path("/sys/devices/system/cpu")
    cpus = sorted(os.sched_getaffinity(0))
    siblings = [(root / f"cpu{i}/topology/thread_siblings_list").read_text().strip()
                for i in cpus]
    mem = {line.split()[0]: int(line.split()[1]) * 1024
           for line in Path("/proc/meminfo").read_text().splitlines()
           if line.startswith(("MemTotal:", "MemAvailable:"))}
    counts = (8, 16) if role == "dut" else (4, 8)
    controllers = Path("/sys/fs/cgroup/cgroup.controllers").read_text().split()
    print(json.dumps(dict(role=role, kernel=platform.release(), arch=platform.machine(),
                          cpus=cpus, siblings=siblings, memory=mem,
                          controllers=controllers,
                          resolution=time.get_clock_info("monotonic").resolution,
                          pressure=Path("/proc/pressure/cpu").read_text(),
                          minimum_cores_gib=counts, accepted=False)))
    if (len(set(siblings)) < counts[0] or mem["MemTotal:"] < counts[1] * GIB
            or mem["MemAvailable:"] < 8 * GIB
            or not {"cpu", "memory", "cpuset"}.issubset(controllers)):
        raise SystemExit(2)


def docker(*args):
    return subprocess.check_output(["docker", *args], text=True, timeout=30).strip()


def validate(row, role, cpu):
    if (row["role"] != role or row["affinity"] != [cpu]
            or not 0 < row["start"] < row["end"]
            or row["elapsed_ns"] != row["end"] - row["start"]
            or not 0 < row["resolution"] <= row["elapsed_ns"] / 1e9):
        raise ValueError("unexpected role, affinity or timer")
    for sample in (row["before"], row["after"]):
        if (sample["cpu.max"] != "10000 100000"
                or sample["cpuset.cpus.effective"] != str(cpu)
                or int(sample["memory.max"]) != 64 << 20
                or int(sample["memory.peak"]) <= 0):
            raise ValueError("unexpected cgroup limits or peak")
    delta = {}
    for key in ("usage_usec", "nr_throttled", "throttled_usec"):
        values = [int(dict(line.split() for line in row[k]["cpu.stat"].splitlines())[key])
                  for k in ("before", "after")]
        delta[key] = values[1] - values[0]
        if values[0] < 0 or delta[key] < 0:
            raise ValueError("counter decreased")


    if not delta["usage_usec"]:
        raise ValueError("no CPU use observed")
    return dict(delta=delta, throttled=bool(delta["nr_throttled"] or delta["throttled_usec"]),
                accepted=False)


def cleanup(name, label):
    # A timed-out create can succeed without returning an ID. Only remove
    # immutable IDs selected by both the private label and exact run name.
    for kind, names, fmt, remove in (
        (("container", "ls", "-a"), {name+"-"+r for r in ROLES}, "{{.Names}}", ("rm", "-f")),
        (("network", "ls"), {name}, "{{.Name}}", ("network", "rm")),
    ):
        rows = docker(*kind, "--no-trunc", "--filter", "label="+label,
                      "--format", "{{.ID}} "+fmt)
        for line in rows.splitlines():
            ident, actual = line.split()
            if actual in names:
                docker(*remove, ident)


@contextmanager
def owned(name, label):
    print(json.dumps(dict(run=name, owner=label)), flush=True)
    try:
        yield
    except (subprocess.TimeoutExpired, KeyboardInterrupt):
        # Give the daemon a second chance to expose a late create.
        try:
            cleanup(name, label)
        finally:
            time.sleep(2)
        raise
    finally:
        cleanup(name, label)


def smoke():
    if os.getenv("DOCKER_HOST") or not docker(
            "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").startswith("unix://"):
        raise RuntimeError("requires a local Unix Docker context without DOCKER_HOST")
    system, n, memory, version, arch = docker(
        "info", "--format", "{{.OSType}} {{.NCPU}} {{.MemTotal}} {{.CgroupVersion}} {{.Architecture}}"
    ).split()
    print(json.dumps(dict(system=system, cpus=int(n), bytes=int(memory), arch=arch,
                          cgroup=version, accepted=False, dut_bytes=8 * GIB)), flush=True)
    if system != "linux" or version != "2" or int(n) < 3:
        raise RuntimeError("requires Linux cgroup v2 and three logical CPUs")
    image, isa = docker("image", "inspect", "--format", "{{.Id}} {{.Architecture}}",
                        "python:3.12-slim").split()
    print(json.dumps(dict(image=image, isa=isa)), flush=True)
    name = "ib-" + uuid.uuid4().hex
    source = Path(__file__).with_name("probe.py").resolve()
    label = "com.inferbraid.perf.owner=" + uuid.uuid4().hex
    with owned(name, label):
        net = docker("network", "create", "--internal", "--label", label, name)
        containers = {}
        for cpu, role in enumerate(ROLES):
            cid = docker("create", "--name", name+"-"+role, "--label", label,
                         "--pull=never", "--network", net, "--network-alias", role,
                         "--cpuset-cpus", str(cpu), "--cpus=.1", "--memory=64m",
                         "--memory-swap=64m", "--pids-limit=16", "--read-only",
                         "--cap-drop=ALL", "--security-opt=no-new-privileges",
                         "--user=65534:65534", "--cgroupns=private",
                         "--mount", f"type=bind,src={source},dst=/probe.py,readonly",
                         "--entrypoint=python", image, "-IB", "/probe.py", role)
            containers[role] = cid
            docker("start", cid)
            if role != "load":
                deadline = time.monotonic() + 12
                while docker("logs", cid) != "ready":
                    if time.monotonic() > deadline or docker(
                            "inspect", "-f", "{{.State.Running}}", cid) != "true":
                        raise RuntimeError(f"{role} did not start")
                    time.sleep(.25)
        for cpu, (role, cid) in enumerate(containers.items()):
            if docker("wait", cid) != "0":
                raise RuntimeError(f"{role} failed")
            row = json.loads(docker("logs", cid).splitlines()[-1])
            print(json.dumps(row | validate(row, role, cpu)), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=(*ROLES, "smoke"))
    args = parser.parse_args()
    if args.mode == "smoke":
        smoke()
    else:
        inventory(args.mode)
