# Parameter files for a first ECS build

The fill-in set for building a deployment that does not exist yet: one file per stack, in the
same `Key=Value` format `capture-env.sh` writes, so `standup.sh` reads it the same way. The
guide is [Build on ECS](../../../../guide/operate/aws-ecs/install.md#build-from-a-parameter-file).

```
example/
  env                 the network, data and platform stack names (defaults; no secrets)
  params/00-network   the four stacks every deployment has
  params/10-data
  params/20-platform
  params/30-ingress   the Console's name, the zone, who may sign in
  optional/40-ec2-pool   copy into params/ to turn the layer on
  optional/50-tts
  optional/60-engines
```

```bash
# from the repository root
cp -r deploy/aws/ecs/example ~/af-first-build           # keep your copy outside the repository
$EDITOR ~/af-first-build/params/30-ingress               # replace every <fill-in: ...>
deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <tag>          # plan
deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <tag> --yes    # build
deploy/aws/ecs/capture-env.sh --profile <p> --region <r>  # once it is up: record what was built
```

- Every value in the repository is fictional. A value written `<fill-in: ...>` is one only you
  know (your zone, your name, your IdP client); `standup.sh` refuses to build while any is left,
  and says which.
- A parameter left out takes the template's default. `cfn/PARAMETERS.md` has every parameter.
- The three SSM secrets are not parameters and are not here: put them in SSM first
  ([Build on ECS](../../../../guide/operate/aws-ecs/install.md)); the preflight checks they exist.
- Nothing in the repository is ever read as live state: the files are read only when
  `--params-dir` names the directory they are in, and `--image-tag` is then required.
