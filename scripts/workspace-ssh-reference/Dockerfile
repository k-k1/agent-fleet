# The reference SSH host of ADR 0152: the released Workspace image plus an SSH server.
ARG BASE
FROM ${BASE}
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-server openssh-sftp-server \
 && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_* \
 && mkdir -p /run/sshd
COPY run.py report.py sshd_config.in allow-local-forwarding.conf /opt/ssh-reference/
USER dev
# Replaces the image entrypoint, which boots a Workspace. Run with `docker run --init`.
ENTRYPOINT []
CMD ["python3", "/opt/ssh-reference/run.py", "--state", "/home/dev/ssh-reference", "--listen", "0.0.0.0:2222"]
