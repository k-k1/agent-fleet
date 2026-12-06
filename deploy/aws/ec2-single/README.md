# Deploy with Docker Compose on a single EC2 instance

For a release installation, follow [Build from AWS CloudShell](../../../guide/operate/aws-ec2-single.md#build-from-aws-cloudshell)
and select `ec2-single` in the installer. This route is available since v0.54.0.
The [Japanese instructions](../../../guide/operate/aws-ec2-single.ja.md#aws-cloudshell-から構築する)
cover the same route.

The CloudFormation template (`cfn.yaml`) provisions an Ubuntu EC2 instance with Docker,
a separate data volume, an Elastic IP, a Route 53 record, and an instance role for AWS
Systems Manager.

| Guide | What it covers |
|---|---|
| [Deploy on a single EC2 instance](../../../guide/operate/aws-ec2-single.md) | Prerequisites, architecture, and operating the deployment |
| [Create the stack manually](../../../guide/operate/aws-ec2-single.md#1-create-the-stack) | Applying the template directly and installing the bundle on the instance |
| [Deploy with Docker Compose](../../../guide/operate/compose/install.md) | Compose configuration on the instance |
| [Protect the instance metadata](../../../guide/operate/aws-ec2-single.md#protect-the-instance-metadata) | IMDSv2 and workspace access to instance metadata |
| [Delete the stack](../../../guide/operate/aws-ec2-single.md#4-delete-the-stack) | Teardown and data retention |
| [Pause, resume and tear down](../../../guide/operate/aws-ec2-single.md#pause-resume-and-tear-down-from-aws-cloudshell) | `pause.sh` and `teardown.sh`, run from CloudShell by the installer |
