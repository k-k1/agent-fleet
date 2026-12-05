---
audience: "Deployment administrators who watch over an AWS ECS (`ecs` / `ecs-ec2`) deployment"
source_of_truth: "`CpDbUnavailableFilter` / `CpDbUnavailableAlarm` and `CpAlarmEmail` in `deploy/aws/ecs/cfn/30-ingress.yaml`, `CpTaskRole` in `20-platform.yaml`"
---

# Set up the alarm for an unreachable database

English | [日本語](alarms.ja.md)

Get an email when the Control Plane can no longer reach its database.
**Configure the alarm immediately after deployment.**

## Alarm behavior

The Control Plane publishes the CloudWatch metric `AgentFleet/<stack>/DbUnavailable` from its `DB_UNAVAILABLE` log entries even when email notifications are disabled. Set `CpAlarmEmail` on `30-ingress` to create an SNS topic and an alarm. SNS sends alarm notifications after the recipient confirms the subscription.

## Health checks and password rotation

The deployment can report healthy infrastructure even when the database is unreachable.

- `/healthz` does not query the database and continues to return `ok`.
- The ALB target continues to report healthy, the ECS service remains at steady state, and CloudFormation reports no drift.
- RDS rotates its managed master password on a schedule. ECS resolves a task definition's `secrets` **once, at task start**, so a running Control Plane keeps presenting the old password.

The Control Plane retrieves the secret again if Postgres rejects the password. The alarm reports a database connection failure that the refresh did not resolve.

## Configure the alarm

1. Deploy `30-ingress` with `CpAlarmEmail` set ([Update stack parameters](options.md#update-stack-parameters)).

   ```bash
   --parameter-overrides CpAlarmEmail=oncall@example.com ...
   ```

2. Confirm the subscription in the SNS confirmation email. **Email notifications remain disabled until confirmation.**
3. Redeploy `20-platform` (below).

`CpAlarmEmail` defaults to empty: the metric exists and nobody is told.

### Redeploy `20-platform` too

`30-ingress` alone is not enough. The password refresh runs as `CpTaskRole`, which needs `secretsmanager:GetSecretValue`.

- The execution role's copy of that permission only injects the variable at start.
- Without the task-role permission, the Control Plane uses the injected password until the next rotation.

Check the log for password refresh failures. Empty output indicates no matching events.

```bash
aws logs filter-log-events --log-group-name "/af/<ingress-stack>/cp" \
  --filter-pattern DB_SECRET_REFRESH_FAILED
```

## Troubleshooting

1. Look for `DB_SECRET_REFRESH_FAILED` with the command above. If it is there, `CpTaskRole` most likely lacks `secretsmanager:GetSecretValue`: redeploy `20-platform`.
2. If the failure persists, force a new deployment of the Control Plane service. The blue/green deployment takes about four minutes and avoids downtime.

   ```bash
   aws ecs update-service --cluster <cluster> --service <cp-service> --force-new-deployment
   ```

Use `/readyz` to check database connectivity from outside the deployment. It queries the database and returns `503` when the database is unreachable.

## Related

- [Build on ECS](install.md)
- [Troubleshoot ECS](troubleshooting.md)
- [Find the cause from the symptom](../diagnose/checklist.md)
