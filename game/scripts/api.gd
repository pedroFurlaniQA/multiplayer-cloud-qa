class_name Api
extends Node
## The player's side of the HTTP API: account, queue, ticket.

var base := "http://127.0.0.1:18080"
var token := ""
var player := ""


## Returns [status, body]. Status 0 means the request never completed.
func send(method: int, path: String, body: Variant = null) -> Array:
	var http := HTTPRequest.new()
	http.timeout = 5.0
	add_child(http)
	var headers := ["Content-Type: application/json"]
	if token != "":
		headers.append("Authorization: Bearer " + token)
	var out := [0, {}]
	if http.request(base + path, headers, method, "" if body == null else JSON.stringify(body)) == OK:
		var r: Array = await http.request_completed
		if r[0] == HTTPRequest.RESULT_SUCCESS:
			var data: Variant = JSON.parse_string(r[3].get_string_from_utf8())
			out = [r[1], data if data is Dictionary else {}]
	http.queue_free()
	return out


func sign_up(nick: String) -> bool:
	var r := await send(HTTPClient.METHOD_POST, "/v1/players", {"name": nick})
	if r[0] != 201:
		return false
	player = r[1].player_id
	r = await send(HTTPClient.METHOD_POST, "/v1/tokens", {"player_id": player, "secret": r[1].secret})
	token = r[1].get("access_token", "")
	return r[0] == 200


## Joins the queue and polls until a match is found. {} if it took too long.
func find_match(limit := 60.0) -> Dictionary:
	var until := Time.get_ticks_msec() + limit * 1000
	var r := await send(HTTPClient.METHOD_POST, "/v1/queue")
	var id := str(r[1].get("ticket_id", ""))
	while Time.get_ticks_msec() < until:
		if r[0] in [200, 202] and r[1].get("status") == "matched":
			return r[1]
		await get_tree().create_timer(0.4 + randf() * 0.2).timeout
		if id == "":
			r = await send(HTTPClient.METHOD_POST, "/v1/queue")
			id = str(r[1].get("ticket_id", ""))
		else:
			r = await send(HTTPClient.METHOD_GET, "/v1/tickets/" + id)
	return {}
