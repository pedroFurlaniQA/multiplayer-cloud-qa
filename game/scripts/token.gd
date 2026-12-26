class_name JoinToken
## Checks the join token issued by the API. Same format as api/token.go.

static func _b64(v: String) -> PackedByteArray:
	v = v.replace("-", "+").replace("_", "/")
	while v.length() % 4 != 0:
		v += "="
	return Marshalls.base64_to_raw(v)


static func _clean(v: String) -> bool:
	var allowed := RegEx.create_from_string("^[A-Za-z0-9_-]+$")
	return v.length() % 4 != 1 and allowed.search(v) != null


## Returns the claims, or {"error": reason}.
static func verify(token: String, key: String, now: float) -> Dictionary:
	var parts := token.split(".")
	if parts.size() != 2 or not _clean(parts[0]) or not _clean(parts[1]):
		return {"error": "bad_token"}
	var crypto := Crypto.new()
	var mac := crypto.hmac_digest(HashingContext.HASH_SHA256, key.to_utf8_buffer(), parts[0].to_utf8_buffer())
	if not crypto.constant_time_compare(mac, _b64(parts[1])):
		return {"error": "bad_token"}
	var json := JSON.new()
	if json.parse(_b64(parts[0]).get_string_from_utf8()) != OK or not json.data is Dictionary:
		return {"error": "bad_token"}
	var c: Dictionary = json.data
	if c.get("typ") != "join" or not c.get("mid") is String or not c.get("sub") is String \
			or int(c.get("seat", -1)) not in [0, 1]:
		return {"error": "bad_token"}
	if now >= float(c.get("exp", 0)):
		return {"error": "expired_token"}
	return c
