"""Isolated test network with loopback, a dummy fallback and no uplink."""
import json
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
    try:
        status = json.loads(subprocess.check_output(args("arm")))
    except subprocess.CalledProcessError:
        subprocess.run(["nft", "-j", "list", "ruleset"])
        raise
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
        print("PASS SOCKS roundtrip and no fallback, crash =", crash)
    subprocess.run(args("release", "-confirm-handle", str(status["handle"])), check=True)
    outbound(False)
    print("PASS explicit release restored fallback")
