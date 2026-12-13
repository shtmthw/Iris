"""A stand-in for OpenRouter in the installer VM tests.

Iris checks OpenRouter's model list at startup. The tests use fake keys, so
they point llm.base_url (IRIS_LLM_BASE_URL) here instead. It answers only
GET /api/v1/models; everything else is a 404, so a test that strays into a
real LLM call fails loudly.

    python3 stub_openrouter.py <port>
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MODEL = "meta/muse-ember-1.1:free"
MODELS = {"data": [{
    "id": MODEL,
    "supported_parameters": ["tools", "response_format"],
    "architecture": {"input_modalities": ["text", "image"]},
}]}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.split("?")[0] == "/api/v1/models":
            if not self.headers.get("Authorization", "").startswith("Bearer e2e-"):
                self.send_error(401)
                return
            body = json.dumps(MODELS).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_error(404)

    def log_message(self, fmt, *args):
        sys.stderr.write("stub: " + (fmt % args) + "\n")


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
