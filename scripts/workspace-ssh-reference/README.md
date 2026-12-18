# Workspace SSH reference host

A disposable SSH server built from the released Workspace image, for the client checks of
[ADR 0152](../../docs/decisions/0152-workspace-ssh.md). It involves no Control Plane or Agent:
the client reaches it through AWS Systems Manager port forwarding. Use synthetic repositories
and test-only sign-ins.

The server runs one `sshd -i` per TCP connection and writes one log per connection.

## Start it (on the EC2 host)

Copy this directory to the host, then:

```sh
sudo docker build -t ssh-reference --build-arg BASE=<released workspace image> .
sudo docker run -d --init --name ssh-reference -p 127.0.0.1:2222:2222 ssh-reference
sudo docker exec -i ssh-reference sh -c 'cat >> ssh-reference/authorized_keys' < client.pub
sudo docker exec ssh-reference cat ssh-reference/ssh_host_ed25519_key.pub
```

The published port is bound to the host's loopback only. Confirm from inside the container that
the instance metadata service is unreachable before anyone signs in there.

## Connect (on the Windows client)

```powershell
aws ssm start-session --target <instance-id> --document-name AWS-StartPortForwardingSession `
  --parameters portNumber=2222,localPortNumber=2222
```

Add to `~/.ssh/config`, and to `~/.ssh/known_hosts` a line `[127.0.0.1]:2222 <host public key>`:

```
Host af-ref
  HostName 127.0.0.1
  Port 2222
  User dev
  IdentityFile ~/.ssh/af_ref_ed25519
  IdentitiesOnly yes
  StrictHostKeyChecking yes
```

A passphrase-protected key has to be in `ssh-agent` for the desktop apps.

## What to run

Restart the container between clients so each gets its own report.

1. OpenSSH: `ssh af-ref` (interactive), `ssh af-ref "exit 7"` (the exit status), `sftp af-ref`
   (put and get a file).
2. VS Code Remote - SSH with `"remote.SSH.remoteServerListenOnSocket": true`: open the synthetic
   project, edit, run a test, close the window, reconnect. Note how the VS Code Server got there
   (the host downloads it, or the client copies it).

Then on the host:

```sh
sudo docker exec ssh-reference python3 /opt/ssh-reference/report.py ssh-reference
```

Record the client version, the remote binary versions, what had to be installed or signed in,
and the report.

## Forwarding

The template refuses all forwarding. If a client fails, run it again with TCP and Unix socket
forwarding on, by adding these arguments to `docker run`:

```sh
python3 /opt/ssh-reference/run.py --state /home/dev/ssh-reference --listen 0.0.0.0:2222 \
  --extra /opt/ssh-reference/allow-local-forwarding.conf
```

The report's `channel open` section then shows which of `direct-tcpip` and
`direct-streamlocal@openssh.com` the client really uses.
