#!/usr/bin/env python3
"""Serve the reference SSH host: one `sshd -i` per TCP connection, one log per connection.

Run as the unprivileged user that SSH clients log in as.
"""
import argparse
import itertools
import pathlib
import socket
import subprocess
import threading
import time


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state", required=True, help="directory holding the keys and logs")
    parser.add_argument("--listen", default="127.0.0.1:2222")
    parser.add_argument("--sshd", default="/usr/sbin/sshd")
    parser.add_argument("--sftp-server", default="/usr/lib/openssh/sftp-server")
    parser.add_argument("--extra", default="", help="file of sshd_config lines that override the template")
    args = parser.parse_args()

    state = pathlib.Path(args.state).resolve()
    logs = state / "logs"
    logs.mkdir(mode=0o700, parents=True, exist_ok=True)
    key = state / "ssh_host_ed25519_key"
    if not key.exists():
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key)], check=True)
    (state / "authorized_keys").touch(mode=0o600)

    template = pathlib.Path(__file__).with_name("sshd_config.in").read_text()
    config = template.replace("@STATE@", str(state)).replace("@SFTP_SERVER@", args.sftp_server)
    if args.extra:
        # Prepended because sshd keeps the first value it reads for a keyword.
        config = pathlib.Path(args.extra).read_text() + config
    config_path = state / "sshd_config"
    config_path.write_text(config)
    subprocess.run([args.sshd, "-t", "-f", str(config_path)], check=True)

    host, port = args.listen.rsplit(":", 1)
    listener = socket.create_server((host, int(port)))
    index = logs / "connections.tsv"
    lock = threading.Lock()
    # Numbering continues across restarts so an earlier run's logs are never appended to.
    start = len(list(logs.glob("conn-*.log"))) + 1

    index.touch(mode=0o600)

    def record(event, number):
        with lock, index.open("a") as out:
            out.write(f"{time.time():.3f}\t{event}\t{number}\n")

    def serve(conn, number):
        record("open", number)
        with conn:
            subprocess.run(
                [args.sshd, "-i", "-f", str(config_path), "-E", str(logs / f"conn-{number:04d}.log")],
                stdin=conn, stdout=conn, check=False,
            )
        record("close", number)

    print(f"listening on {args.listen}; state in {state}", flush=True)
    for number in itertools.count(start):
        conn, _ = listener.accept()
        threading.Thread(target=serve, args=(conn, number), daemon=True).start()


if __name__ == "__main__":
    main()
