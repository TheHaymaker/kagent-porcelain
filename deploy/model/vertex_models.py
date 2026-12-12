"""List what this Cloud project can call on Vertex AI, from inside the model
gateway's pod (its Workload Identity is the one the gateway calls with).

up.sh vertex-models pipes this to python3 in the litellm container. For each
candidate it prints:

  catalogue  whether Model Garden lists the model (free metadata read)
  call       answered / refused (with the reason Vertex gives); a call is
             one request capped at one output token, so a full run costs
             well under a cent. Image models are never called (each call
             makes an image); only their catalogue entry is read.
  price      input and output USD per million tokens from LiteLLM's bundled
             price table, or "no price" (the gateway would meter it at $0)

It enables nothing and accepts no terms. A refusal that names terms, a
Marketplace subscription or billing is a step for a person.
"""

import json
import os
import sys
import urllib.error
import urllib.request

PROJECT = os.environ["VERTEX_PROJECT"]
REGION = os.environ.get("VERTEX_REGION", "us-central1")

# (family, publisher, model id, how to call, location)
#   gemini: generateContent; claude: rawPredict (Messages API);
#   openapi: the OpenAI-compatible MaaS endpoint; rawmistral: Mistral's
#   rawPredict; none: catalogue only.
CANDIDATES = [
    ("gemini", "google", "gemini-2.5-flash-lite", "gemini", "global"),
    ("gemini", "google", "gemini-2.5-flash", "gemini", "global"),
    ("gemini", "google", "gemini-2.5-pro", "gemini", "global"),
    ("gemini", "google", "gemini-3-flash", "gemini", "global"),
    ("gemini", "google", "gemini-3-pro", "gemini", "global"),
    ("gemini", "google", "gemini-3-pro-preview", "gemini", "global"),
    ("gemini", "google", "gemini-3-flash-preview", "gemini", "global"),
    ("gemini", "google", "gemini-3.1-pro-preview", "gemini", "global"),
    ("gemini", "google", "gemini-3.1-flash", "gemini", "global"),
    ("gemini", "google", "gemini-3.1-flash-lite", "gemini", "global"),
    ("gemini", "google", "gemini-3.5-flash", "gemini", "global"),
    ("gemini", "google", "gemini-3.5-flash-lite", "gemini", "global"),
    ("gemini", "google", "gemini-3.7-flash", "gemini", "global"),
    ("gemini", "google", "gemini-3.8-flash", "gemini", "global"),
    ("gemini", "google", "gemini-4-hydrogen", "gemini", "global"),
    ("gemini", "google", "gemini-4-neon", "gemini", "global"),
    ("gemini", "google", "gemini-4-carbon", "gemini", "global"),
    ("gemini", "google", "gemini-4-argon", "gemini", "global"),
    ("claude", "anthropic", "claude-opus-5-5", "claude", "global"),
    ("claude", "anthropic", "claude-sonnet-5-5", "claude", "global"),
    ("claude", "anthropic", "claude-haiku-5-5", "claude", "global"),
    ("claude", "anthropic", "claude-fable-5-2", "claude", "global"),
    ("open", "moonshotai", "kimi-k2-thinking-maas", "openapi", "global"),
    ("open", "deepseek-ai", "deepseek-v3.2-maas", "openapi", "global"),
    ("open", "deepseek-ai", "deepseek-v3.1-maas", "openapi", "global"),
    ("open", "deepseek-ai", "deepseek-r1-0528-maas", "openapi", "global"),
    ("open", "qwen", "qwen3-coder-480b-a35b-instruct-maas", "openapi", "global"),
    ("open", "qwen", "qwen3-235b-a22b-instruct-2507-maas", "openapi", "global"),
    ("open", "meta", "llama-4-maverick-17b-128e-instruct-maas", "openapi", "global"),
    ("open", "openai", "gpt-oss-120b-maas", "openapi", "global"),
    ("open", "zai-org", "glm-4.7-maas", "openapi", "global"),
    ("open", "minimaxai", "minimax-m2-maas", "openapi", "global"),
    ("open", "mistralai", "mistral-medium-3", "rawmistral", REGION),
    ("open", "mistralai", "codestral-2", "rawmistral", REGION),
    ("image", "google", "gemini-2.5-flash-image", "none", "global"),
    ("image", "google", "gemini-3-pro-image-preview", "none", "global"),
    ("image", "google", "gemini-3.1-flash-image", "none", "global"),
    ("image", "google", "gemini-3-pro-image", "none", "global"),
    ("image", "google", "gemini-nano-banana-2.1", "none", "global"),
    ("image", "google", "gemini-nano-banana-3", "none", "global"),
    ("image", "google", "imagen-4.0-generate-001", "none", REGION),
    ("image", "google", "imagen-4.0-fast-generate-001", "none", REGION),
]


def token():
    req = urllib.request.Request(
        "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
        headers={"Metadata-Flavor": "Google"})
    with urllib.request.urlopen(req, timeout=10) as r:
        return json.load(r)["access_token"]


TOKEN = token()


def host(loc):
    return "aiplatform.googleapis.com" if loc == "global" else f"{loc}-aiplatform.googleapis.com"


def request(method, url, body=None, bill=True):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json"}
    if bill:
        headers["x-goog-user-project"] = PROJECT
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except Exception as e:  # network, timeout
        return 0, str(e).encode()


def reason(code, raw):
    try:
        d = json.loads(raw)
        if isinstance(d, list):
            d = d[0]
        msg = (d.get("error") or {}).get("message") or d.get("message") or raw.decode()[:200]
    except Exception:
        msg = raw.decode(errors="replace")[:200]
    return f"HTTP {code}: " + " ".join(str(msg).split())[:220]


def catalogue(pub, model):
    code, raw = request("GET", f"https://aiplatform.googleapis.com/v1beta1/publishers/{pub}/models/{model}", bill=False)
    if code == 200:
        d = json.loads(raw)
        stage = d.get("launchStage", "")
        return "listed" + (f" ({stage.lower()})" if stage else "")
    return "not listed" if code == 404 else reason(code, raw)


def call(pub, model, how, loc):
    base = f"https://{host(loc)}/v1/projects/{PROJECT}/locations/{loc}"
    if how == "gemini":
        url = f"{base}/publishers/google/models/{model}:generateContent"
        body = {"contents": [{"role": "user", "parts": [{"text": "Say OK"}]}],
                "generationConfig": {"maxOutputTokens": 1}}
    elif how == "claude":
        url = f"{base}/publishers/anthropic/models/{model}:rawPredict"
        body = {"anthropic_version": "vertex-2023-10-16", "max_tokens": 1,
                "messages": [{"role": "user", "content": "Say OK"}]}
    elif how == "openapi":
        url = f"{base}/endpoints/openapi/chat/completions"
        body = {"model": f"{pub}/{model}", "max_tokens": 1,
                "messages": [{"role": "user", "content": "Say OK"}]}
    elif how == "rawmistral":
        url = f"{base}/publishers/mistralai/models/{model}:rawPredict"
        body = {"model": model, "max_tokens": 1, "messages": [{"role": "user", "content": "Say OK"}]}
    else:
        return "not called (image model)"
    code, raw = request("POST", url, body)
    if code == 200:
        return "answered"
    return "refused " + reason(code, raw)


def prices():
    try:
        import litellm
        return litellm.model_cost
    except Exception:
        return {}


COST = prices()


def price(pub, model, family):
    keys = [f"vertex_ai/{model}", model, f"vertex_ai/{pub}/{model}", f"vertex_ai/{model.removesuffix('-maas')}",
            f"vertex_ai/{pub}/{model.removesuffix('-maas')}"]
    for k in keys:
        c = COST.get(k)
        if not c:
            continue
        if family == "image" and c.get("output_cost_per_image"):
            return f"${c['output_cost_per_image']:.3f}/image"
        i, o = c.get("input_cost_per_token"), c.get("output_cost_per_token")
        if i is not None and o is not None:
            return f"${i * 1e6:.2f} in / ${o * 1e6:.2f} out per 1M tokens"
    return "no price in LiteLLM"


def main():
    only = set(sys.argv[1:])
    print(f"project {PROJECT}, regional location {REGION}; LiteLLM prices for {len(COST)} models")
    for family, pub, model, how, loc in CANDIDATES:
        if only and family not in only:
            continue
        print(f"  {family:6} {pub}/{model} [{loc}]")
        print(f"         catalogue: {catalogue(pub, model)}")
        print(f"         call:      {call(pub, model, how, loc)}")
        print(f"         price:     {price(pub, model, family)}")
    # What Model Garden lists from partner and open publishers, so a model
    # missing from the candidates above still shows up.
    for pub in ("google", "anthropic", "moonshotai", "deepseek-ai", "qwen", "meta", "mistralai", "openai", "zai-org", "minimaxai"):
        code, raw = request("GET", f"https://aiplatform.googleapis.com/v1beta1/publishers/{pub}/models?pageSize=100", bill=False)
        if code != 200:
            print(f"  catalogue {pub}: {reason(code, raw)}")
            continue
        names = sorted(m.get("name", "").rsplit("/", 1)[-1] for m in json.loads(raw).get("publisherModels", []))
        print(f"  catalogue {pub}: {', '.join(names) or '(none)'}")


if __name__ == "__main__":
    main()
