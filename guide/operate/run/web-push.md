---
audience: "the deployment administrator who lets members get push notifications on phones"
source_of_truth: "the Control Plane's Web Push service (`control-plane/internal/pushsrv`, `control-plane/internal/webpush`) and its environment variables"
---

# Enable Web Push

English | [日本語](web-push.ja.md)

Enable Web Push to notify members of questions, approval requests, and completed turns on phones and computers while the Console is closed. Enable the feature on the Control Plane and allow outbound HTTPS to browser push services.

Push notifications use a VAPID key pair specific to the deployment. The Control Plane signs each notification and sends it directly to the push service selected by the browser (Google, Mozilla, Apple, or Microsoft).

## Configure Web Push

1. Generate a private key by encoding 32 random bytes as unpadded base64url.

   ```
   openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'
   ```

2. Set the following Control Plane environment variables and restart the Control Plane. The configuration location depends on the deployment type.

   - Docker Compose uses `.env`. Run `docker compose up -d` to recreate the Control Plane container. `docker compose restart` does not reload `.env`.
   - Kubernetes uses the overlay’s `cp.env`. Store the private key in the `af-cp-secrets` Secret.
   - Native deployments use the environment of `af start` or `Environment=` in the systemd unit.
   - AWS ECS uses the stack parameters in [On ECS](#on-ecs).

   | Variable | Meaning |
   |---|---|
   | `AF_WEB_PUSH=true` | Enables Web Push. When unset or set to another value, the sender and subscription API stay disabled, and the Console hides the setting. |
   | `AF_WEB_PUSH_VAPID_PRIVATE_KEY` | The key from step 1. Required. Keep it secret like the other deployment secrets; the public half is derived from it. |
   | `AF_WEB_PUSH_SUBJECT` | A contact for the push services, `mailto:you@example.com` or an `https://` URL. Required. A value in any other form leaves Web Push off, with a warning in the log. |
   | `AF_WEB_PUSH_ENDPOINT_HOSTS` | Optional. Extra push-service hosts to accept, comma-separated. A leading dot means any subdomain (`.push.example.com`). |
   | `AF_NOTIFICATION_DRAIN_INTERVAL` | Optional, default `15s`. How often the Control Plane collects each running workspace's notifications, so a question reaches the phone while no Console is open. It runs only while Web Push is on. |

3. Check the log for `web push enabled`. The sender and subscription API are now active. As a member, open Settings → "Notifications" and enable "**Push to this device**" ([Get notified](../../user/settings/notifications.md#get-push-notifications-on-your-phone)).

If `AF_WEB_PUSH=true` is set but the key or the contact is missing or malformed, the Control Plane logs a warning and runs with Web Push off. It does not stop.

## On ECS

On the AWS ECS deployments (`ecs`, `ecs-ec2`) the Control Plane's environment is the `30-ingress` stack, so you set Web Push through its parameters. A variable added by hand to the task definition is reverted by the next update that registers a new task definition (a new image tag, for example).

1. Make the key as in step 1 above and put it in SSM as a SecureString **before** you switch Web Push on. A switch pointing at a parameter that does not exist stops the task from starting, and `standup.sh` refuses to run without it.

   ```bash
   aws ssm put-parameter --profile <profile> --region <region> --type SecureString \
     --name <SsmPrefix>/web-push-vapid-key \
     --value "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')"
   ```

   `<SsmPrefix>` is `30-ingress`'s parameter, `/af-cp` by default, which the execution role already reads. Keep the default: a prefix outside `/af-cp/` and `/af-ws/` needs the role's `ssm-read` policy widened. Type or generate the value in your own terminal and keep a copy in your secret store: a lost or replaced key makes every member's subscription invalid

2. Deploy `30-ingress` with the switch and the contact.

   ```bash
   cd deploy/aws/ecs
   aws cloudformation deploy --profile <profile> --region <region> \
     --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
     --capabilities CAPABILITY_NAMED_IAM \
     --parameter-overrides WebPush=on WebPushSubject=mailto:you@example.com
   ```

   | Parameter | Meaning |
   |---|---|
   | `WebPush` | `on` sets `AF_WEB_PUSH=true` and reads the key from `<SsmPrefix>/web-push-vapid-key`. `off` (the default) leaves Web Push off. |
   | `WebPushSubject` | `AF_WEB_PUSH_SUBJECT`, `mailto:` or `https://`. Required with `WebPush=on`: the deploy is refused without it. |
   | `WebPushEndpointHosts` | Optional. `AF_WEB_PUSH_ENDPOINT_HOSTS`. |
   | `NotificationDrainInterval` | Optional. `AF_NOTIFICATION_DRAIN_INTERVAL`. |

   Use the same `--profile` and `--region` as in step 1. `CFN_BUCKET` is `20-platform`'s output `CfnTemplatesBucket` ([Build on ECS](../aws-ecs/install.md#3-deploy-30-ingress)). The three parameters below `WebPush` are read only while the switch is on. `update.sh` does not set or clear any of these, so the next update keeps them
3. Check the log for `web push enabled` and Settings → "Notifications" as in step 3 above.

Keep the key stable. To turn Web Push off, deploy `WebPush=off`; leave the SSM parameter in place so that switching it on again does not invalidate the devices. `teardown.sh --purge-secrets` deletes it with the other secrets under the default `/af-cp/`; without the flag it is kept.

Nothing is needed for the egress on ECS. With the default `SsmPrefix` and the AWS-managed `aws/ssm` key there is no IAM change either. The Control Plane task leaves through the VPC's NAT gateway, not the workspaces' egress gateway, so the hosts below are reachable as they are. The parameters are listed in [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#web-push), and the other options in [Set timers, GitHub sign-in and outside engines](../aws-ecs/options.md#set-timers-github-sign-in-and-outside-engines).

## Allow outbound HTTPS

The Control Plane POSTs each push to the endpoint the member's browser registered. Allow outbound HTTPS (port 443) from the Control Plane to these hosts:

| Push service | Host |
|---|---|
| Chrome, Edge and other Chromium browsers, Android | `fcm.googleapis.com` |
| Firefox | `updates.push.services.mozilla.com` and `*.push.services.mozilla.com` |
| Safari, iPhone and iPad home-screen apps | `*.push.apple.com` |
| Windows notification service | `*.notify.windows.com` |

- A subscription whose endpoint is on any other host is refused when it is registered, so a member cannot aim the Control Plane at an internal address. Add a host with `AF_WEB_PUSH_ENDPOINT_HOSTS` and open the same host in your firewall or proxy.
- Admin → Egress governs what workspaces reach, not the Control Plane's own outbound traffic. Open these hosts in the network the Control Plane runs in.
- Members' browsers also need to reach the push services, which they do on their own. Nothing is opened inbound.

## Notification events

- Web Push covers questions, plans waiting for approval, permission requests, finished turns and failed auto-run turns. Other notifications stay in the notification center.
- The payload carries the session name, the kind, the tenant, what started the session, and an internal account ID. When the browser can identify a push as being for a different account, it shows a notice without session details. An older service worker or missing account information can leave the details visible.
- The text of a question is added only when a tenant administrator allows it under the tenant's "Limits & idle" settings, and it is cut short. The setting is stored even while Web Push is off, but the switch itself appears in the Console only once Web Push is on, so set it after switching on.
- A session on screen in another Console of the same member is not pushed, and members can switch each kind off. A member confirmed inactive at send time is skipped. If the server cannot read the member's status, it can still send to a device the member holds, with the question text omitted.
- A push the service cannot deliver within an hour is dropped. One member can register up to 20 devices.
### Notification queues and drops

Notifications pass through two bounded queues. In the first queue, each notification waits for member, settings, and device data to be read. In the second queue, each device send waits for one of 32 workers.

The Control Plane drops a push if either queue is full or if it waits more than 30 seconds for a worker after entering the second queue. Drops appear in the log as `web push: ... dropped`.

## Troubleshooting

| Symptom | Cause and resolution |
|---|---|
| The section is missing in Settings | Web Push is off or its settings are invalid. Check `AF_WEB_PUSH`, the key and the contact, and the log line at start. |
| Devices register but nothing arrives | Outbound HTTPS to the push hosts is blocked. Test from the Control Plane's network. On an iPhone the Console must be opened from the Home Screen icon. |
| Every device says it was set up before the push key changed | The private key was replaced. Every subscription is invalid by design: each member turns push off and on again on each device. Keep the key stable. |
| Every browser says it cannot receive push notifications | The Console is not served over HTTPS. Browsers offer push only on a secure origin, so `PUBLIC_BASE_URL` must be `https://`. |
| A device registered on an unusual host is skipped | Add the host to `AF_WEB_PUSH_ENDPOINT_HOSTS`. The subscription is kept, not deleted, so it works once the host is allowed. |

## Related

- [Get notified](../../user/settings/notifications.md): what members set
- [Use it on a phone](../../user/start/phone.md): adding the Console to the Home Screen
- [Control outbound traffic](../secure/egress.md): the workspaces' egress, which is separate from this
