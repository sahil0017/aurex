"""Client for a running AUREX server. Copy this file into your project.

    with aurex.connect("/path/to/mydb") as db:
        db.rows("FIND RECORDS IN users WHERE name = $1", "Ann")   # list of dicts

Needs `aurex-cli -db /path/to/mydb serve` to be running, and no other packages.
"""
import json
import os
import socket
import threading


class AurexError(Exception):
    """The server refused the statements. `results` has those that ran before."""

    def __init__(self, message, results=()):
        super().__init__(message)
        self.results = list(results)


class Connection:
    """One session. Threads take turns; use one connection each for transactions."""

    def __init__(self, path, agent="user", locked=False):
        self._lock = threading.Lock()
        self._sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self._in = None
        try:
            self._sock.connect(os.path.join(path, "aurex.sock"))
            self._in = self._sock.makefile("rb")
            self._send({"Agent": agent, "Locked": locked})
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
