import * as assert from "node:assert";
import * as protocol from "../protocol";

const { parseEvent, serializeCommand } = protocol;

suite("protocol", () => {
	const guards = {
		streamStopped: protocol.isStreamStopped,
		protocolError: protocol.isProtocolError,
		hello: protocol.isHello,
	};

	// Lines as axe writes them.
	const lines = {
		frame:
			'{"streamId":"a", "frame":{"device":"iPhone 16 Pro","file":"HogeView.swift","data":"AAAA"}}',
		streamStarted: '{"streamId":"a","streamStarted":{"previewCount":3}}',
		streamStopped:
			'{"streamId":"a","streamStopped":{"reason":"build_error","message":"Build failed","diagnostic":""}}',
		streamStatus:
			'{"streamId":"a","streamStatus":{"phase":"building","diagnostic":""}}',
		inputStatus: '{"streamId":"a","inputStatus":{"error":"no text field"}}',
		protocolError: '{"streamId":"","protocolError":{"message":"invalid"}}',
		hello: '{"streamId":"","hello":{"protocolVersion":1}}',
	};
	for (const [kind, line] of Object.entries(lines)) {
		test(`reads ${kind}`, () => {
			const event = parseEvent(line);
			assert.ok(event);
			assert.deepStrictEqual(event, JSON.parse(line));
			const matching = Object.entries(guards).filter(([, is]) => is(event));
			assert.deepStrictEqual(
				matching.map(([name]) => name),
				kind in guards ? [kind] : [],
			);
		});
	}

	test("accepts what a newer axe adds", () => {
		const event = parseEvent('{"streamId":"a","future":{}}');
		assert.ok(event);
		assert.ok(!Object.values(guards).some((is) => is(event)));
	});

	test("only events about axe itself come without a stream", () => {
		for (const event of ['"hello":{}', '"protocolError":{}']) {
			assert.strictEqual(parseEvent(`{${event}}`)?.streamId, "");
		}
		assert.strictEqual(parseEvent('{"frame":{"data":"AAAA"}}'), undefined);
		assert.strictEqual(parseEvent('{"streamId":1,"frame":{}}'), undefined);
	});

	test("rejects other output", () => {
		for (const line of [
			"",
			"panic: x",
			'{"streamId":"a"',
			"[1]",
			"1",
			"null",
		]) {
			assert.strictEqual(parseEvent(line), undefined, line);
		}
	});

	test("a command is one line", () => {
		const command = {
			streamId: "a",
			addStream: {
				file: '/my app/"Hoge"\n画面.swift',
				deviceType: "type",
				runtime: "runtime",
			},
		};
		const line = serializeCommand(command);
		assert.ok(!line.includes("\n"));
		assert.deepStrictEqual(JSON.parse(line), command);
	});
});
