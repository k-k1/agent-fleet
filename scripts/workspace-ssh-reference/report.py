#!/usr/bin/env python3
"""Summarise the reference host's logs: channels, requests, refusals and concurrency.

Takes the state directory given to run.py. Prints no file names, commands or payloads.
"""
import collections
import pathlib
import re
import sys

PATTERNS = {
    "channel open": re.compile(r"server_input_channel_open: ctype (\S+)"),
    "channel request": re.compile(r"server_input_channel_req: channel \d+ request (\S+)"),
    "global request": re.compile(r"server_input_global_request: rtype (\S+)"),
    "subsystem": re.compile(r"Starting session: subsystem '([^']+)'"),
    "refused": re.compile(
        r"(server_input_channel_open: failure \S+|refused \S+ port forward|"
        r"request to connect to (?:host|path)\b)"
    ),
}


def main(state):
    logs = pathlib.Path(state) / "logs"
    totals = {name: collections.Counter() for name in PATTERNS}
    print("connection\tauthenticated\tsessions_opened\tmax_concurrent_sessions")
    for path in sorted(logs.glob("conn-*.log")):
        text = path.read_text(errors="replace")
        live, peak, opened = set(), 0, 0
        for line in text.splitlines():
            for name, pattern in PATTERNS.items():
                if match := pattern.search(line):
                    totals[name][match.group(1)] += 1
            if match := re.search(r"session_open: session (\d+): link with channel", line):
                live.add(match.group(1))
                opened += 1
                peak = max(peak, len(live))
            elif match := re.search(r"session_close: session (\d+) ", line):
                live.discard(match.group(1))
        authenticated = "yes" if "Accepted publickey" in text else "no"
        print(f"{path.stem}\t{authenticated}\t{opened}\t{peak}")

    open_now, peak = set(), 0
    index = logs / "connections.tsv"
    for line in index.read_text().splitlines() if index.exists() else []:
        _, event, number = line.split("\t")
        if event == "open":
            open_now.add(number)
            peak = max(peak, len(open_now))
        else:
            open_now.discard(number)
    print(f"\nmax concurrent connections: {peak}; still open: {len(open_now)}")
    for name, counter in totals.items():
        print(f"\n{name}:")
        for value, count in sorted(counter.items()):
            print(f"  {count}\t{value}")


if __name__ == "__main__":
    main(sys.argv[1])
