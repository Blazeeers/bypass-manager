package automation

// Effective — развёрнутые значения всех переключателей: preset с global
// overrides и предельными ограничениями preset (manual/profile).
func (s Settings) Effective() map[Switch]State {
	return s.EffectiveWith(Constraints{})
}

// EffectiveWith — то же с дополнительными слоями profile/rule/capability/
// safety. Порядок силы источников: preset < global < profile < rule <
// capability < safety.
//
// Запреты сильнее разрешений:
//   - в preset manual переключатели manualLocked нельзя включить ни global
//     override, ни слоем profile/rule (только более строгое значение
//     применяется, источник — этот слой);
//   - в preset profile переключатели profileLocked нельзя поднять глобальным
//     override; явное разрешение приходит только из слоя profile/rule;
//   - слой profile/rule сильнее global override в любом preset (например,
//     запрет fallback профилем не отменяет preset automatic).
//
// Desired — что запрошено preset и global override; Effective — итог после
// всех ограничений, Source/Reason объясняют итог. Невалидные значения слоёв
// игнорируются.
func (s Settings) EffectiveWith(c Constraints) map[Switch]State {
	out := make(map[Switch]State, len(switchSpecs))
	preset := s.Preset
	if !validPreset(preset) {
		preset = PresetAutomatic
	}
	for i := range switchSpecs {
		sp := &switchSpecs[i]
		pv := sp.valueFor(preset)
		desired := pv
		globalVal, hasGlobal := s.Overrides[sp.name]
		if hasGlobal && validateSwitchValue(sp.name, globalVal) != nil {
			hasGlobal = false
		}
		if hasGlobal {
			desired = globalVal
		}
		cur := pv
		src := SourcePreset
		reason := "значение preset " + string(preset)
		rejected := ""

		apply := func(layer Source, con Constraint, defaultReason string) {
			if validateSwitchValue(sp.name, con.Value) != nil {
				return
			}
			v := con.Value
			r := con.Reason
			if r == "" {
				r = defaultReason + ": " + string(sp.name)
			}
			if !valuesEqual(v, pv) {
				if layer == SourceGlobal {
					if preset == PresetManual && sp.manualLocked {
						rejected = "preset manual запрещает автоматическое действие " + string(sp.name)
						return
					}
					if preset == PresetProfile && sp.profileLocked {
						rejected = "preset profile не разрешает " + string(sp.name) +
							" глобальным override; нужно явное правило профиля"
						return
					}
				}
				if preset == PresetManual && sp.manualLocked {
					rejected = "preset manual запрещает автоматическое действие " + string(sp.name)
					return
				}
			}
			cur = v
			src = layer
			reason = r
			rejected = ""
		}
		applyLayer := func(layer Source, m map[Switch]Constraint, defaultReason string) {
			con, ok := lookupConstraint(m, sp.name)
			if !ok {
				return
			}
			apply(layer, con, defaultReason)
		}

		if hasGlobal {
			apply(SourceGlobal, Constraint{Value: globalVal, Reason: "явный override пользователя"}, "global override")
		}
		applyLayer(SourceProfile, c.Profile, "ограничение профиля")
		applyLayer(SourceRule, c.Rule, "правило")
		applyLayer(SourceCapability, c.Capability, "недоступная возможность")
		applyLayer(SourceSafety, c.Safety, "ограничение безопасности")

		if rejected != "" && src == SourcePreset {
			src = SourceSafety
			reason = rejected
		}
		out[sp.name] = State{Desired: desired, Effective: cur, Source: src, Reason: reason}
	}
	return out
}

func lookupConstraint(m map[Switch]Constraint, sw Switch) (Constraint, bool) {
	if m == nil {
		return Constraint{}, false
	}
	c, ok := m[sw]
	return c, ok
}
