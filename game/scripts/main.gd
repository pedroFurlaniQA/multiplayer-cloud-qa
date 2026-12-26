extends Node
## One project, three programs. The arguments after "--" choose which:
##   --server              dedicated server
##   --bots N [options]    N headless players that print one JSON line each
##   (nothing)             the game window

func _ready() -> void:
	var args := parse(OS.get_cmdline_user_args())
	var script := "res://scripts/client.gd"
	if args.has("server"):
		script = "res://scripts/server.gd"
	elif args.has("bots"):
		script = "res://scripts/bots.gd"
	var node: Node = load(script).new()
	if not args.has("server"):
		node.set("args", args)
	add_child(node)


static func parse(raw: PackedStringArray) -> Dictionary:
	var out := {}
	var i := 0
	while i < raw.size():
		var name := raw[i].trim_prefix("--")
		if i + 1 < raw.size() and not raw[i + 1].begins_with("--"):
			out[name] = raw[i + 1]
			i += 1
		else:
			out[name] = "1"
		i += 1
	return out
