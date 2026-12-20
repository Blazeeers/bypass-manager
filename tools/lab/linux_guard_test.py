"""Isolated test network with loopback, a dummy fallback and no uplink."""
import json
import tempfile
import atexit
import os
import pathlib
import socket
import socketserver
import subprocess
import sys
import threading
import time

ns, exe = sys.argv[1:]
host = "192.0.2.1"
if not ns.startswith("bypass-ci-") or os.path.samefile("/proc/self/ns/net", "/proc/1/ns/net"):
    raise RuntimeError("no disposable namespace")
if not os.path.samefile("/proc/self/ns/net", "/run/netns/" + ns):
    raise RuntimeError("wrong namespace")
if socket.if_nameindex() != [(1, "lo")]:
    raise RuntimeError("expected an empty namespace")


def ip(*args):
    subprocess.run(["ip", *args], check=True)


def args(action, *extra):
    return [exe, action, "-namespace", ns, "-host", host, *extra]


def packets():
    return int(pathlib.Path("/sys/class/net/fallback/statistics/tx_packets").read_text())


def outbound(blocked):
    before = packets()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        try:
            sock.sendto(b"probe", (host, 8000))
        except PermissionError:
            if not blocked:
                raise
    time.sleep(0.1)
    if (packets() == before) != blocked:
        raise RuntimeError("unexpected fallback traffic")


class Socks(socketserver.StreamRequestHandler):
    def handle(self):
        self.connection.settimeout(4)
        head = self.rfile.read(2)
        if not head:
            return
        self.rfile.read(head[1])
        self.wfile.write(bytes([5, 0]))
        req = self.rfile.read(10)
        if not req:
            return
        if req != bytes([5, 1, 0, 1]) + socket.inet_aton(host) + bytes([31, 64]):
            raise RuntimeError("unexpected SOCKS destination")
        self.wfile.write(bytes([5, 0, 0, 1, 127, 0, 0, 1, 31, 64]))
        self.wfile.write(self.rfile.read(4).upper())


ip("link", "set", "lo", "up")
ip("link", "add", "fallback", "type", "dummy")
ip("link", "set", "fallback", "up")
ip("address", "add", "192.0.2.20/24", "dev", "fallback")
ip("neigh", "replace", host, "lladdr", "02:00:00:00:00:01", "nud", "permanent", "dev", "fallback")
outbound(False)
with socketserver.ThreadingTCPServer(("127.0.0.1", 0), Socks) as socks:
    threading.Thread(target=socks.serve_forever, daemon=True).start()
    profile = tempfile.TemporaryDirectory()
    unprivileged = dict(user=65534, group=65534, extra_groups=[], env={"HOME":profile.name,"PATH":"/usr/bin:/bin"})
    os.chown(profile.name, 65534, 65534)
    def start_agent(command, **kw):
        p = subprocess.Popen(command, **kw)
        def cleanup():
            if p.poll() is None:
                p.terminate()
                p.wait(timeout=10)
        atexit.register(cleanup)
        return p
    def ctl(action, *extra):
        return json.loads(subprocess.check_output(["/usr/lib/bypass-manager/bypass-ctl",action,"-data-dir",profile.name,*extra],**unprivileged))
    def health():
        return ctl("status")["health"]["guard"]
    service = start_agent(args("serve","-client-uid","65534","-allow-arm","-stats"))
    daemon = start_agent(["/usr/lib/bypass-manager/bypass-manager","serve","-linux-guard","-data-dir",profile.name],**unprivileged)
    for _ in range(80):
        if os.path.exists(profile.name+"/endpoint.json"):
            break
        time.sleep(0.1)
    initial = health()
    if not initial["can_arm"] or initial["state"]!="unarmed" or initial["stats_available"]:
        raise RuntimeError(initial)
    for _ in range(2):
        result = ctl("guard-arm","-instance",initial["instance_id"],"-operation-id","live-guard")
        if result["state"]!="armed":
            raise RuntimeError(result)
    print("PASS unprivileged arm and replay")
    status = json.loads(subprocess.check_output(args("status")))
    outbound(True)
    for crash in (False, True):
        child = subprocess.Popen(args("bridge", "-port", str(socks.server_address[1])), stdout=subprocess.PIPE)
        try:
            if json.loads(child.stdout.readline())["state"] != "routed":
                raise RuntimeError("bridge not ready")
            with socket.create_connection((host, 8000), timeout=5) as conn:
                conn.sendall(b"test")
                if conn.recv(4, socket.MSG_WAITALL) != b"TEST":
                    raise RuntimeError("payload mismatch")
            if subprocess.run(args("release", "-confirm-handle", str(status["handle"]))).returncode == 0:
                raise RuntimeError("guard released under active tunnel")
            observed = health()
            if not observed["stats_available"] or observed["traffic"]["rx_bytes"]<=0:
                raise RuntimeError(observed)
            time.sleep(1.05)
            if not health()["traffic"]["intervals"]:
                raise RuntimeError("no chart samples")
            stats = json.loads(subprocess.check_output(args("stats")))
            if stats["rx_bytes"] <= 0 or stats["tx_bytes"] <= 0:
                raise RuntimeError("no tunnel traffic recorded")
            print("PASS active release refused, interface counters", stats)
        finally:
            if crash:
                child.kill()
            else:
                child.terminate()
            result = child.wait(timeout=10)
        if not crash and result:
            raise RuntimeError("unclean stop")
        for _ in range(50):
            if "bypass-tun-bm" not in dict(socket.if_nameindex()).values():
                break
            time.sleep(0.1)
        else:
            raise RuntimeError("orphaned TUN")
        outbound(True)
        observed = health()
        if observed["state"]!="armed" or observed["stats_available"] or "traffic" in observed:
            raise RuntimeError(observed)
        print("PASS SOCKS roundtrip and no fallback, crash =", crash)
    subprocess.run(args("release", "-confirm-handle", str(status["handle"])), check=True)
    outbound(False)
    if health()["state"]!="unarmed" or health()["can_arm"]:
        raise RuntimeError("activation permission not consumed")
    service.terminate()
    service.wait(timeout=5)
    if health()["state"]!="unknown":
        raise RuntimeError("stale guard status")
    print("PASS explicit release restored fallback, missing service is unknown")
