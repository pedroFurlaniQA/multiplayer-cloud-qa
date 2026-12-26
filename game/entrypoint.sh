#!/bin/sh
# Godot does not turn SIGTERM into a clean exit, so the shell does: on TERM it
# leaves a mark the server looks for, and waits for the matches to end.
rm -f /tmp/drain
/usr/local/bin/godot --headless --path /game -- --server &
pid=$!
if [ "$FAULT" = "sigterm_drop" ]; then
	trap 'kill -9 $pid' TERM INT
else
	trap 'touch /tmp/drain' TERM INT
fi
while kill -0 $pid 2>/dev/null; do
	wait $pid
	code=$?
done
exit $code
