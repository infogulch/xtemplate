# Host with explicit port computes base+1..base+8 links
GET http://localhost:8080/
Host: localhost:9000

HTTP 200
[Asserts]
body contains "//localhost:9001/"
body contains "//localhost:9008/"

# Host without port defaults to port 80 (81..88)
GET http://localhost:8080/
Host: example.local

HTTP 200
[Asserts]
body contains "//example.local:81/"
body contains "//example.local:88/"

# IPv6 literal Host with port preserves bracketed address
GET http://localhost:8080/
Host: [::1]:9000

HTTP 200
[Asserts]
body contains "//[::1]:9001/"
body contains "//[::1]:9008/"
