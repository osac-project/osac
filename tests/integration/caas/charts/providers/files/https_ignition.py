import ssl
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer


server = ThreadingHTTPServer(
    ("0.0.0.0", 8443),
    partial(SimpleHTTPRequestHandler, directory="/ignition"),
)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/tls/tls.crt", "/tls/tls.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
