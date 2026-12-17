# af-ssh-helper

The OpenSSH `ProxyCommand` for Workspace SSH (ADR 0152, preview). It runs on the developer's
device and relays the SSH byte stream; it does not implement SSH.

This is a prototype: it does not sign in yet, and the Control Plane relay it will talk to does
not exist. `ws` reaches the Workspace Agent's endpoint directly on a test machine, and `tcp`
reaches a forwarded port of the reference host (`scripts/workspace-ssh-reference`).

```
go build -o af-ssh-helper .                                  # this machine
GOOS=windows GOARCH=amd64 go build -o af-ssh-helper.exe .    # Windows
```

```
Host my-workspace
  User dev
  ProxyCommand af-ssh-helper tcp 127.0.0.1:2222
```
