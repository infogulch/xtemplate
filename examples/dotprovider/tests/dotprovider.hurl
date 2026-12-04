GET http://localhost:8080/
HTTP 200
[Asserts]
body contains "Widget"
body contains "Gadget"
body contains "Gizmo"

GET http://localhost:8080/products/1
HTTP 200
[Asserts]
body contains "Widget costs $9.99"

GET http://localhost:8080/products/999
HTTP 404
