// Package pluginv1 owns the external plugin carrier contract.
//
// The protobuf API is category-split and intentionally has no generic Invoke
// method. The WASM carrier uses inferbraid.wasm.v1: alloc, free, describe,
// init, and invoke accept i32 parameters and return one i32 status; stage
// payloads are protobuf bytes. The CEL carrier uses inferbraid.cel.v1, which
// fixes visible variables, functions, return types, and cost limits. Neither
// carrier receives ambient network, filesystem, credential, or host access.
//
// Hand-written SDK types remain available until protobuf generation is enabled.
package pluginv1
