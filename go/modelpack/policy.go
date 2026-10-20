package modelpack

import (
	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type Conditions = packs.Conditions

type DecodePolicy = packs.DecodePolicy

type DeviceChoice = packs.DeviceChoice

type DeviceDecision = packs.DeviceDecision

const DecodeCPU = packs.DecodeCPU

const DecodeDevice = packs.DecodeDevice

func ParseDecodePolicies(b []byte) (map[string]DecodePolicy, error) {
	return packs.ParseDecodePolicies(b)
}

func DecodePolicyFor(profile string) DecodePolicy {
	return packs.DecodePolicyFor(profile)
}

func SystemConditions() Conditions {
	return packs.SystemConditions()
}
