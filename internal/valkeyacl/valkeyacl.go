// SPDX-License-Identifier: Apache-2.0

// Package valkeyacl holds what a binding's Valkey user may run (technical specification §7.9.3): the driver gives its
// users these commands, and the conformance kit runs an app under the same.
package valkeyacl

// Commands are the commands of a binding's user. The categories hold commands that name the keys they touch;
// everything else is listed one by one. Not here, among others: SCAN, KEYS, RANDOMKEY, DBSIZE, FLUSHDB, FLUSHALL,
// SWAPDB, MOVE, CLIENT TRACKING, LIST, KILL, PAUSE and UNBLOCK, PUBSUB, FUNCTION and FCALL, SCRIPT FLUSH and KILL,
// INFO, CONFIG, ACL, MONITOR, and the cluster calls that list keys.
var Commands = []string{
	"-@all",
	"+@string", "+@hash", "+@list", "+@set", "+@sortedset", "+@stream", "+@bitmap", "+@hyperloglog", "+@geo",
	"+@transaction", "-pfdebug", "-pfselftest",
	// keys
	"+del", "+unlink", "+exists", "+type", "+ttl", "+pttl", "+expire", "+pexpire", "+expireat", "+pexpireat",
	"+expiretime", "+pexpiretime", "+persist", "+rename", "+renamenx", "+copy", "+touch", "+dump",
	"+object|encoding", "+object|freq", "+object|idletime", "+object|refcount",
	// the server's clock, which names no key: kombu's Redis transport runs it in the script that records the queues
	// of an expiring binding, so without it Celery's remote control and event consumers fail (§7.9.8)
	"+time",
	// the connection's own business
	"+ping", "+echo", "+select", "+quit", "+reset", "+auth", "+hello", "+wait", "+readonly", "+readwrite", "+asking",
	"+client|setname", "+client|getname", "+client|id", "+client|info", "+command",
	"+cluster|slots", "+cluster|shards", "+cluster|keyslot",
	// pub/sub, limited by the channel pattern
	"+subscribe", "+unsubscribe", "+psubscribe", "+punsubscribe", "+publish", "+ssubscribe", "+sunsubscribe",
	"+spublish",
	// scripts, whose every command is checked against the same rules; not stored functions, which all users share
	"+eval", "+evalsha", "+eval_ro", "+evalsha_ro", "+script|load", "+script|exists",
}
