---
audience: "Whoever exposes the Control Plane on a public host name"
source_of_truth: "The Control Plane's routes outside authentication (`control-plane/routes.go` and others), `deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# Expose the Control Plane to the internet

English | [日本語](public-internet.ja.md)

A Control Plane on a public hostname can receive requests from vulnerability scanners within hours. Review the endpoints accessible without a session, inspect access logs, and restrict traffic at the network boundary.

## Endpoints that do not require a session

Requests without a session receive HTTP 401 except at the endpoints below.

| Endpoint type | Paths and behavior |
|---|---|
| Sign-in and health checks | `/healthz`, `/readyz`, `/login`, `/login/<tenant>`, `/oauth2/*`, `/brand/*` |
| Entry points with their own authentication | `/internal/*`, `/mcp`, `/git/*` and others. Each authenticates on its own and answers 404 when not enabled |

## Inspect access logs

Use the HTTP status code in the access log to identify the result. For example, `GET /actuator/heapdump 401 0s` shows a request that failed authentication. Filter on `401` to count probes.

## Restrict traffic sources

Restricting accepted sources is the most effective measure for an internal-only deployment. On AWS, set `AlbIngressCidr` in `00-network` to the organization’s IP address range. Requests from other sources do not reach the ALB. This setting incurs no additional charge.

Analyze and block requests by source IP address outside the Control Plane. The Control Plane does not block individual source IP addresses before authentication.

| Goal | Tool and behavior |
|---|---|
| Analysis by source | Use ALB access logs. |
| Request blocking | Use AWS WAF in `30-ingress`. It is disabled by default. |

The AWS WAF offers only two choices:

| Parameter | Effect |
|---|---|
| `WafRateLimitPer5Min` | Requests per 5 minutes from one IP before it is blocked. Console polling counts too, so keep it well above what a whole office behind one NAT sends. |
| `WafIpReputation` | Adds AWS's managed IP reputation list (known scanners and botnets). Only active when `WafRateLimitPer5Min` is greater than 0. It matches on the source, so it cannot break legitimate traffic. |

> [!WARNING]
> The Agent Fleet AWS WAF configuration omits signature rules such as the core rule set, SQLi, and XSS. Chat, file writes, and terminal input can contain code and shell commands.
> For example, legitimate requests can contain `'; DROP TABLE` or `../../etc/passwd`. Applying these rules can cause unexpected HTTP 403 responses and make the WAF difficult to identify as the cause.

## Related

- [Understand the threat model and residual risks](../secure/threat-model.md)
- [Control outbound traffic](../secure/egress.md)
- [Configure AWS WAF](../aws-ecs/options.md#configure-aws-waf)
