---
audience: "SREs deploying Agent Fleet on a Kubernetes cluster other than GKE with cluster administrator access"
source_of_truth: "Manifests in `deploy/kubernetes/`"
---

# Deploy on a Kubernetes cluster outside GKE

English | [日本語](other-clusters.ja.md)

Deploy Agent Fleet on a Kubernetes cluster other than GKE with the generic overlay `deploy/kubernetes/overlays/generic`. This overlay contains only the base manifests.

## Prerequisites

- Review [Preparation for other clusters](prepare.md#preparation-for-other-clusters) and provision the resources that Terraform provides on GKE.
- Meet [cluster prerequisites](overview.md#prerequisites) P1–P14 and verify that the address ranges meet P15. Agent Fleet does not verify these conditions automatically.
- Add the Control Plane (CP) ingress NetworkPolicy before the first apply and arrange backups of `af-cp-data`. This provides the same protections as the GKE configuration from the first CP startup.

## Deployment procedure

Set the shell variables and copy the overlay. If you store it outside the repository, follow the [overlay path configuration](gke.md#store-the-overlay-outside-the-repository).

```bash
OVERLAY=<your overlay>     # where your copy of overlays/generic lives
CP_NS=<cpNamespace>        # deployment.yaml's cpNamespace
WS_NS=<wsNamespace>        # deployment.yaml's wsNamespace
cp -r deploy/kubernetes/overlays/generic "$OVERLAY"
```

1. Configure the copied `deployment.yaml`.
   - Set `cpNamespace` and `wsNamespace` with a prefix unique to the deployment.
   - Select a StorageClass that meets P3.
   - Set `workspaceImage` and the CP tag under `images:` in `kustomization.yaml`.
   - Verify that the pod, service, node, and control-plane address ranges meet P15.
2. Set `PUBLIC_BASE_URL`, `PUBLIC_DOMAIN`, the sign-in settings, and `SUPER_ADMIN_EMAILS` in `cp.env`. Configure these options as needed.

   | Condition | Setting |
   |---|---|
   | Workspaces must run on specific nodes | Set `AF_K8S_NODE_SELECTOR` in `cp.env`. |
   | Images require a pull secret | Set `AF_K8S_IMAGE_PULL_SECRET` in `cp.env`. Create the Secret in step 5. |

3. **Restrict incoming traffic before starting the CP.** The base manifests have no ingress policy for the CP namespace. A connection that reaches port 8099 can impersonate any user. Copy `components/gke/cp-networkpolicy.yaml` into the overlay and configure the following.
   - Replace the two Google `ipBlock` entries for port 8099 with the namespace and labels of the ingress controller pods, or their source addresses.
   - Replace `af-placeholder-ws` in the port 8098 rule with `wsNamespace`. The overlay rewrites the policy's namespace but leaves this label as provided.
   ```bash
   cp deploy/kubernetes/components/gke/cp-networkpolicy.yaml "$OVERLAY/cp-networkpolicy.yaml"
   # edit it as above, add `- cp-networkpolicy.yaml` under resources: in kustomization.yaml, then:
   kubectl kustomize "$OVERLAY" | grep -A3 'name: cp-ingress'   # namespace: your cpNamespace
   ```
4. Apply the overlay. It creates the two namespaces, the CP, RBAC, and the NetworkPolicies, including the CP ingress policy. The CP pod stays in `CreateContainerConfigError` until step 5.
   ```bash
   kubectl config current-context                # the cluster you mean
   kubectl apply -k "$OVERLAY"
   ```
5. Create the Secret in the CP namespace and wait for the rollout. Include the keys specified in [Handle the deployment keys](../secure/deployment-keys.md) and set `AF_DATABASE_URL` to the store's DSN.

   Add the secrets required by the sign-in methods you use to the same Secret (`GOOGLE_OAUTH_CLIENT_SECRET`, `AF_OIDC_<ID>_CLIENT_SECRET`, or `GITHUB_OAUTH_CLIENT_SECRET`).

   If the images require a pull secret, create it in `$WS_NS` with the name configured in `AF_K8S_IMAGE_PULL_SECRET`.
   ```bash
   kubectl -n "$CP_NS" create secret generic af-cp-secrets \
     --from-literal=AF_MASTER_KEY="$(cat master-key)" \
     --from-literal=AF_COOKIE_SECRET="$(openssl rand -hex 32)" \
     --from-literal=AF_DATABASE_URL="$(cat database-url)" \
     --from-literal=GOOGLE_OAUTH_CLIENT_SECRET="$(cat google-client-secret)"
   kubectl -n "$CP_NS" rollout status deployment/af-cp
   ```
6. Configure ingress in front of the `af-cp` Service (port 8099). Use the source allowed by the policy in step 3.
   - Enable WebSockets and set a long idle timeout.
   - For `AF_TRUSTED_PROXY_HOPS`, count the proxies that append to `X-Forwarded-For` and that every connection to the CP must traverse. See [GKE load balancer configuration](gke.md#7-review-load-balancer-connection-limits) for the reason. Reapply the overlay after changing this setting.
7. Configure backups for claim `af-cp-data`. See the [GKE backup scope](backup.md#backup-scope) for an example.
8. Verify that the cluster meets all prerequisites P1–P14. Agent Fleet does not verify these conditions automatically.

Before modifying manifests, review the [manifest change restrictions](overview.md#manifest-change-restrictions).

## Related

- [Build on GKE](gke.md): its step 8 checks apply here too
- [Replace nodes and recover workspaces](nodes.md)
