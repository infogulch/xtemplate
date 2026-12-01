# Public landing page renders for anonymous without create form or delete buttons.
GET http://localhost:8080/

HTTP 200
[Asserts]
body contains "Anonymous"
body not contains "hx-post=\"/notes\""
body not contains "hx-delete="

# Anonymous is rejected fail-closed (401) on protected routes.
GET http://localhost:8080/notes

HTTP 401

POST http://localhost:8080/notes
[FormParams]
title: Sneaky

HTTP 401

DELETE http://localhost:8080/notes/1

HTTP 401

# Bob (member) sees Add form and Delete ONLY on his own note (id=2), not Alice's (id=1).
GET http://localhost:8080/
X-Remote-User: bob

HTTP 200
[Asserts]
body contains "Signed in as <strong>bob</strong>"
body contains "hx-post=\"/notes\""
body contains "hx-delete=\"/notes/2\""
body not contains "hx-delete=\"/notes/1\""

# Bob cannot delete Alice's note (403 Forbidden).
DELETE http://localhost:8080/notes/1
X-Remote-User: bob

HTTP 403

# Bob can create a new note (id=3) and sees Delete for it.
POST http://localhost:8080/notes
X-Remote-User: bob
[FormParams]
title: Bob second note

HTTP 200
[Asserts]
body contains "Bob second note"
body contains "hx-delete=\"/notes/3\""
body not contains "hx-delete=\"/notes/1\""

# Bob can delete his own newly created note (id=3).
DELETE http://localhost:8080/notes/3
X-Remote-User: bob

HTTP 200
[Asserts]
body not contains "Bob second note"

# Carol (member) can read notes, sees NO Delete buttons, and cannot delete Bob's note.
GET http://localhost:8080/notes
X-Remote-User: carol

HTTP 200
[Asserts]
body contains "Admin roadmap"
body contains "Bob draft note"
body not contains "hx-delete="

DELETE http://localhost:8080/notes/2
X-Remote-User: carol

HTTP 403

# Alice (admin) sees Delete on ALL notes and can delete Bob's note.
GET http://localhost:8080/notes
X-Remote-User: alice

HTTP 200
[Asserts]
body contains "hx-delete=\"/notes/1\""
body contains "hx-delete=\"/notes/2\""

DELETE http://localhost:8080/notes/2
X-Remote-User: alice

HTTP 200
[Asserts]
body not contains "Bob draft note"
body contains "Admin roadmap"
