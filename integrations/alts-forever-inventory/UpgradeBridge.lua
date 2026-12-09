-- Appended to Upgrades.lua by install.py: shares its existing rules and scoring.
-- BEGIN MARKETLENS INVENTORY BRIDGE
function ns.InventoryAssess(c, link, complete)
    local data
    if C_TooltipInfo and C_TooltipInfo.GetHyperlink then
        local ok, value = pcall(C_TooltipInfo.GetHyperlink, link)
        if ok then data = value end
    end
    local info = Describe(link, data)
    if info == nil then return { text = "Loading item data", pending = true } end
    if info == false then return { text = "Not equipment", other = true } end
    if not (data and type(data.lines) == "table") then
        return { text = "Requirements unavailable", pending = true }
    end
    local cls = CLASSES[c.class]
    if not cls or not c.level then return { text = "Character data unknown" } end
    local from = UsableFrom(info, cls)
    if not from or (info.classes and not ClassAllowed(info.classes, c.class)) then
        return { text = "Cannot equip", usable = false }
    end
    local need = max(info.level, from)
    if need > c.level then return { text = "Requires level " .. need, usable = false, later = true } end
    for _, r in ipairs(info.requires or {}) do
        if not c.profs then return { text = "Profession data unknown" } end
        local skill = c.profs[ns.ProfKey(c, r[1])]
        if not skill or skill < r[2] then
            return { text = "Requires " .. r[1] .. " " .. r[2], usable = false }
        end
    end
    if Untrained(c, info) then return { text = "Needs training", usable = false } end
    local skillID = info.class == WEAPON_CLASS and WEAPON_SKILL[info.sub]
        or info.class == ARMOR_CLASS and ARMOR_SKILL[info.sub]
    local trainingUnknown = skillID and not (c.skills and c.skills[DEFENSE_SKILL])
    local base = trainingUnknown and "Class can equip; training unknown" or "Can equip"
    local result = { text = base, usable = not trainingUnknown or nil, trainingUnknown = trainingUnknown }
    if not c.gear then result.text = base .. "; gear unknown"; return result end
    local gain, empty, _, slot, _, note = Compare(c, info, link, true)
    if gain == false then result.text = base .. "; loading gear"; result.pending = true; return result end
    if gain == nil then result.text = base .. "; comparison unavailable"; return result end
    if empty and not complete then
        result.text = base .. "; slot not recorded"
        return result
    end
    result.slot, result.replaced, result.note = slot, c.gear[slot], note
    result.role = ns.RoleName(ns.RoleOf(c))
    if info.loc == "INVTYPE_2HWEAPON" then result.offhand = c.gear[17] end
    result.gain, result.empty = gain, empty
    result.upgrade = (gain > 0 or empty) and note ~= "held" and note ~= "only"
    if result.upgrade then
        result.text = empty and "Upgrade: empty slot" or (gain == math.huge and "Estimated upgrade" or string.format("Est. upgrade +%.1f%%", gain))
    elseif note == "held" then result.text = "No upgrade: set bonus"
    elseif note == "only" then result.text = "Adds set bonus; weaker stats"
    else result.text = gain == 0 and "Can equip; equal score" or "Can equip; weaker" end
    if trainingUnknown then result.text = result.text .. "; training unknown" end
    return result
end
-- END MARKETLENS INVENTORY BRIDGE
