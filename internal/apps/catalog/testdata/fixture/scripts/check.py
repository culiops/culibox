"""Check the agent's answer. Writes pass, retry or fail with a short message."""
import json
import os

with open(os.path.join("in", "think", "output.json")) as f:
    think = json.load(f)

verdict = {"check": "pass", "message": ""}
if not think.get("headline"):
    verdict = {"check": "retry", "message": "The headline is empty. Write one sentence."}

os.makedirs("out", exist_ok=True)
with open(os.path.join("out", "output.json"), "w") as f:
    json.dump(verdict, f)
