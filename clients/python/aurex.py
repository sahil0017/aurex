"""Client for AUREX. Copy this file into your project.

    with aurex.connect("/path/to/mydb") as db:
        db.rows("FIND RECORDS IN users WHERE name = $1", "Ann")   # list of dicts

Needs the aurex-cli command, and no other packages. If no server is running for the database,
this starts one, which stops when nothing has used it for a minute. AUREX_CLI can say where the
command is. For a server elsewhere, which needs no command here, use the address that CREATE
TOKEN gives in place of the path, set AUREX_URL to it, or give its parts:

    aurex.connect("aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT")
    aurex.connect()   # uses AUREX_URL
    aurex.connect(host="host", user="AGENT", token="TOKEN", cert="FINGERPRINT")

The address of a cluster has several hosts: @a:7878,b:7878,c:7878. This finds the one that takes
changes, waiting up to 10 seconds, and otherwise one that can be read. If it is lost later, a
statement raises ConnectionError; connect again to go on.
"""
import hashlib
import json
import os
import socket
import ssl
import subprocess
import threading
import time
import urllib.parse


class AurexError(Exception):
    """The server refused the statements. `results` has those that ran before."""

    def __init__(self, message, results=()):
        super().__init__(message)
        self.results = list(results)


def _parts(address):
    """Splits an address into the arguments of _dial, for each of its hosts."""
    before, at, rest = address.partition("@")
    hosts, mark, query = rest.partition("?")
    url = urllib.parse.urlsplit(before + "@host" + mark + query)
    user, token = urllib.parse.unquote(url.username or ""), urllib.parse.unquote(url.password or "")
    if url.password is None:  # an address from an earlier version has only the token
        user, token = None, user
    cert = urllib.parse.parse_qs(url.query).get("cert", [""])[0]
    each = [urllib.parse.urlsplit("aurex://" + h) for h in hosts.rstrip("/").split(",")]
    if not at or not token or len(cert) != 64 or not all(h.hostname for h in each):
        raise ValueError("an address looks like aurex://AGENT:TOKEN@host:7878?cert=FINGERPRINT")
    return [(h.hostname, h.port or 7878, user, token, cert) for h in each]


def _dial(host, port, user, token, cert, timeout=10):
    """Connects to a server on a network and returns the socket and the login."""
    if not token or not cert:
        raise ValueError("a server on a network needs host, token and cert, which CREATE TOKEN gives in its address")
    # The certificate is not signed by an authority. It must be exactly the one expected.
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.minimum_version = ssl.TLSVersion.TLSv1_3
    context.check_hostname = False
    context.verify_mode = ssl.CERT_NONE
    plain = socket.create_connection((host, port), timeout=timeout)
    try:
        sock = context.wrap_socket(plain, server_hostname=host)
    except BaseException:
        plain.close()
        raise
    if hashlib.sha256(sock.getpeercert(True)).hexdigest() != cert.lower():
        sock.close()
        raise ConnectionError("this is not the expected server: its certificate has another fingerprint")
    sock.settimeout(None)
    return sock, {"Agent": user or "", "Token": token}


def _start(path):
    """Starts a server for the database in the background, unless there is one."""
    command = os.environ.get("AUREX_CLI") or "aurex-cli"
    try:
        done = subprocess.run([command, "-db", path, "start"], stdin=subprocess.DEVNULL,
                              stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    except FileNotFoundError:
        raise ConnectionError(
            f"no server is running for {path}, and there is no command {command} to start one. Install it with: "
            "go install github.com/sahil0017/aurex/cmd/aurex-cli@latest") from None
    if done.returncode == 2:
        raise ConnectionError(f"{command} is an earlier version, which cannot start a server by itself; update it")
    if done.returncode:
        raise ConnectionError(done.stderr.strip())


class Connection:
    """One session. Threads take turns; use one connection each for transactions."""

    def __init__(self, path=None, agent="user", locked=False, *, host=None, port=7878, user=None, token=None, cert=None):
        self._lock = threading.Lock()
        if host:
            if path is not None:
                raise TypeError("give either a path or address, or a host")
            self._begin(*_dial(host, port, user, token, cert))
            return
        if user or token or cert:
            raise TypeError("user, token and cert need a host")
        if path is None:
            path = os.environ.get("AUREX_URL")
            if not path:
                raise ValueError("give the folder or address of a database, or set AUREX_URL")
        path = os.fspath(path)
        if path.startswith("aurex://"):  # the token decides the agent
            self._find(_parts(path))
            return
        for attempt in range(5):
            sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            try:
                sock.connect(os.path.join(path, "aurex.sock"))
                self._begin(sock, {"Agent": agent, "Locked": locked})
                return
            except (FileNotFoundError, ConnectionError):  # none, or one that was just stopping
                sock.close()
                if attempt == 4:
                    raise
            except BaseException:
                sock.close()
                raise
            _start(path)

    def _find(self, servers):
        """Connects to the server that takes changes, or after some time to one that can be read."""
        if len(servers) == 1:
            self._begin(*_dial(*servers[0]))
            return
        end = time.monotonic() + 10
        while True:
            late, wait, refused, error = time.monotonic() > end, False, False, None
            for server in servers:
                try:
                    sock, hello = _dial(*server, timeout=2)
                    sock.settimeout(10)  # for the login only
                    self._begin(sock, hello)
                    sock.settimeout(None)
                except (OSError, AurexError) as err:
                    error = err
                    refused = refused or str(err).startswith("login refused")
                    wait = wait or "not ready" in str(err)
                    continue
                if not self._copy or late:
                    return
                wait = True
                self.close()
            if error and (late or refused and not wait):
                raise error
            time.sleep(0.3)

    def _begin(self, sock, hello):
        self._sock, self._in = sock, None
        try:
            self._in = sock.makefile("rb")
            self._send(hello)
        except BaseException:
            self.close()
            raise

    def _send(self, message):
        line = json.dumps(message, allow_nan=False).encode() + b"\n"
        with self._lock:
            try:
                self._sock.sendall(line)
                reply = self._in.readline()
                if not reply.endswith(b"\n"):
                    raise ConnectionError("lost the connection to AUREX; the statements may or may not have been saved")
            except BaseException:
                self.close()  # a late reply must not answer the next request
                raise
        reply = json.loads(reply)
        self._copy = reply.get("Copy", False)
        results = reply["Results"] or []
        if reply["Error"]:
            raise AurexError(reply["Error"], results)
        return results

    def execute(self, aql, *args, **named):
        """Run statements. Fill $1, $2 with args, or $name with named ones.

        Returns one dict per statement, with any of: message, columns, rows, notices.
        """
        if args and named:
            raise TypeError("use either positional or named parameters")
        values = named or {str(i): v for i, v in enumerate(args, 1)}
        return self._send({"AQL": aql, "Args": values})

    def rows(self, aql, *args, **named):
        """Run statements and return the last one's rows as dicts."""
        results = self.execute(aql, *args, **named)
        last = results[-1] if results else {}
        return [dict(zip(last["columns"], row)) for row in last.get("rows", ())]

    def close(self):
        if self._in:
            self._in.close()
        self._sock.close()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()


connect = Connection
