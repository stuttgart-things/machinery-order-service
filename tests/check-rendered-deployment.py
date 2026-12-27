#!/usr/bin/env python3
"""Check the rendered deployment (.github/workflows/render-deployment.yaml).

usage: check-rendered-deployment.py <profile> <rendered.yaml>

A render can succeed and still miss something, so this checks that the core
objects are there and that every config.*PollInterval of the profile arrives
in the ConfigMap (prPollInterval -> PR_POLL_INTERVAL).
"""

import re
import sys

import yaml

KINDS = {"Namespace", "CustomResourceDefinition", "ServiceAccount", "ClusterRole",
         "ClusterRoleBinding", "ConfigMap", "Deployment", "Service"}


def check(profile, docs):
    docs = [d for d in docs if d]
    problems = [f"no {k} rendered" for k in sorted(KINDS - {d.get("kind") for d in docs})]
    data = next((d.get("data") or {} for d in docs if d.get("kind") == "ConfigMap"), {})
    for key, want in profile.items():
        if not key.endswith("PollInterval"):
            continue
        env = re.sub(r"(?<!^)([A-Z])", r"_\1", key.removeprefix("config.")).upper()
        if data.get(env) != want:
            problems.append(f"{key} is {want!r}, but the ConfigMap has {env}={data.get(env)!r}")
    return problems


def main():
    with open(sys.argv[1]) as p, open(sys.argv[2]) as r:
        docs = list(yaml.safe_load_all(r))
        problems = check(yaml.safe_load(p), docs)
    for p in problems:
        print(f"::error::{p}")
    if problems:
        sys.exit(1)
    print(f"{len(docs)} manifests, ok")


if __name__ == "__main__":
    main()
