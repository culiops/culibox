"""Check the agent's answer. Writes pass, retry or fail with a short message."""
import json
import os

verdict = {"check": "pass", "message": ""}

# The agent step can be skipped by its when; then there is nothing to check.
path = os.path.join("in", "think", "output.json")
if os.path.exists(path):
    with open(path) as f:
        think = json.load(f)
    if not think.get("headline"):
        verdict = {"check": "retry", "message": "The headline is empty. Write one sentence."}

os.makedirs("out", exist_ok=True)
with open(os.path.join("out", "output.json"), "w") as f:
    json.dump(verdict, f)
