local _, ns = ...
if ns.disabled then return end
local M = {}
ns.InventoryLedger = M
local PLACES = { "bags", "bank", "mail", "equip" }
local function ID(link) return type(link) == "string" and tonumber(link:match("item:(%d+)")) end
local function Variant(link, id)
    return type(link) == "string" and (link:match("(item:[^|]+)") or link) or ("item:" .. id)
end
M.Variant = Variant
function M.GearComplete(c, saved)
    if not (saved and saved.gearComplete) then return false end
    for slot = 1, 19 do
        if (saved.gear or {})[slot] ~= (c.gear or {})[slot] then return false end
    end
    return true
end
function M.Characters()
    local list = {}
    for key, c in pairs(ns.db.chars) do
        if type(c) == "table" then list[#list + 1] = { key = key, c = c } end
    end
    table.sort(list, function(a, b)
        if (a.key == ns.charKey) ~= (b.key == ns.charKey) then return a.key == ns.charKey end
        return a.key < b.key
    end)
    return list
end

-- Aggregate identical variants, keeping every individual source location for details.
-- Counts are authoritative; layouts add links/locations but never add extra inventory.
function M.Build(scope)
    local groups, list = {}, {}
    for _, entry in ipairs(M.Characters()) do
        local key, c = entry.key, entry.c
        local saved = AltsForeverInventoryDB and AltsForeverInventoryDB.chars[key]
        for _, place in ipairs(PLACES) do
            local remaining = {}
            for id, n in pairs((scope == "all" or place == "bags") and c[place] or {}) do
                if type(id) == "number" and type(n) == "number" and n > 0 then remaining[id] = n end
            end
            local function Add(id, count, link, location, bound, precise)
                local left = remaining[id] or 0
                count = math.min(count, left)
                if count <= 0 then return end
                remaining[id] = left - count
                local variant = Variant(link, id)
                local group = groups[variant]
                if not group then
                    group = { id = id, link = link or ("item:" .. id), variant = variant, precise = precise,
                        total = 0, sources = {}, assessments = {} }
                    groups[variant], list[#list + 1] = group, group
                end
                group.total = group.total + count
                local scannedAt = saved and saved[place .. "At"] or (place == "bank" and c.bankAt)
                    or (place == "mail" and c.mailAt)
                group.sources[#group.sources + 1] = { key = key, c = c, place = place,
                    count = count, location = location, bound = bound, precise = precise,
                    at = scannedAt or c.updated or c.seen, scanned = scannedAt ~= nil }
            end
            if place == "bags" or place == "bank" then
                local bags = place == "bags" and ns.CARRIED_BAGS or ns.BANK_TABS
                for _, bag in ipairs(bags or {}) do
                    for slot, value in ipairs(c.layout and c.layout[bag] or {}) do
                        local id, n = ns.SlotItem(value)
                        if id then
                            local link = c.links and c.links[bag] and c.links[bag][slot]
                            local snap = saved and saved.slots and saved.slots[bag] and saved.slots[bag][slot]
                            local bound
                            if snap and snap.id == id and snap.count == n
                                and (not link or snap.variant == Variant(link, id)) then
                                bound = snap.bound
                                link = snap.link or link
                            end
                            Add(id, n, link, "Container " .. bag .. ", slot " .. slot, bound, link ~= nil)
                        end
                    end
                end
            elseif place == "equip" then
                local slots = {}
                for slot in pairs(c.gear or {}) do slots[#slots + 1] = slot end
                table.sort(slots)
                for _, slot in ipairs(slots) do
                    local link = c.gear[slot]
                    local id = ID(link)
                    if id then Add(id, 1, link, "Equipment slot " .. slot, nil, true) end
                end
            end
            for id, n in pairs(remaining) do
                if n > 0 then Add(id, n, nil, "Recorded count; exact slot unavailable", nil, false) end
            end
        end
    end
    for _, g in ipairs(list) do
        local name, link, quality, _, _, _, _, _, loc, texture, sellPrice, class, subclass, bind = C_Item.GetItemInfo(g.link)
        g.name = (type(g.link) == "string" and g.link:match("|h%[(.-)%]|h")) or name or ("Item #" .. g.id)
        g.icon, g.bind, g.loaded = texture, bind, name ~= nil
        g.quality, g.sellPrice, g.class, g.subclass, g.loc = quality, sellPrice, class, subclass, loc
        g.category = (class == 2 or class == 4) and "gear" or (class == 7 or class == 5) and "materials" or "other"
        if loc == "INVTYPE_BODY" or loc == "INVTYPE_TABARD" then g.category = "other" end
        g.search = (g.name .. " " .. g.id):lower()
        if not name and C_Item.RequestLoadItemDataByID then C_Item.RequestLoadItemDataByID(g.id) end
    end
    table.sort(list, function(a, b)
        if a.name ~= b.name then return a.name < b.name end
        return a.variant < b.variant
    end)
    return list
end

-- Sale advice is advisory only. Unknown snapshots must never become a green light
-- to sell, and changing the recipient filter must not hide another alt's upgrade.
function M.Advice(g)
    if not g.loaded then return "review", "Review: item data missing", "Wait for the item information to load." end
    for _, s in ipairs(g.sources) do
        if s.place == "equip" then return "keep", "Keep: currently equipped", "At least one copy is equipped on " .. s.key .. "." end
    end
    if g.category == "materials" then
        return "keep", "Crafting material", "Not evaluated for crafting needs. Keep what you need; compare auction and vendor prices for surplus."
    end
    if g.category ~= "gear" then
        if g.class == 15 and g.quality == 0 and (g.sellPrice or 0) > 0 then
            return "vendor", "Vendor candidate", "Poor-quality miscellaneous item with vendor value. Check quest and crafting needs before selling."
        end
        return "review", "Review use before selling", "Recipes, consumables, bags, quest items and other non-gear are not evaluated for character needs."
    end
    if not g.precise then return "review", "Review: exact stats unknown", "Log into the owner to record the item's full variant." end
    local uncertain = false
    for _, e in ipairs(M.Characters()) do
        local r = M.Assess(g, e.key)
        if r.upgrade then
            return "keep", r.access == "blocked" and "Keep: upgrade, transfer blocked" or "Keep: potential upgrade",
                e.key .. ": " .. r.text .. ". Check the character details before selling."
        end
        if r.later then return "keep", "Keep: usable at a later level", e.key .. ": " .. r.text end
        if r.note then return "keep", "Keep: set bonus involved", "Review the set bonus tradeoff for " .. e.key .. "." end
        if r.usable ~= false then
            local saved = AltsForeverInventoryDB and AltsForeverInventoryDB.chars and AltsForeverInventoryDB.chars[e.key]
            if r.usable == nil or r.gain == nil or r.pending or r.other or not M.GearComplete(e.c, saved)
                or not saved.equipAt or time() - saved.equipAt > 86400 then uncertain = true end
        elseif r.text ~= "Cannot equip" then uncertain = true end
    end
    if uncertain then return "review", "Review: alt data incomplete", "No safe sale conclusion: some gear, training, requirements or recent scans are missing." end
    local unbound, unknown = false, false
    for _, s in ipairs(g.sources) do
        if g.bind == 0 or (g.bind == 2 and s.bound == false) then unbound = true
        elseif s.bound ~= true and g.bind ~= 1 and g.bind ~= 4 then unknown = true end
    end
    if unknown then return "review", "Review: binding unknown", "Log into the owner and refresh the item's binding information." end
    if unbound then return "auction", "Auction candidate", "No upgrade found in the recorded gear. Check auction value against vendor value; demand and sale prices are not evaluated." end
    if (g.sellPrice or 0) > 0 then
        return "vendor", "Vendor candidate", "Bound gear with no upgrade found in recent recorded gear. Check off-spec, cosmetic and other uses first."
    end
    return "review", "Review before discarding", "No upgrade found, but this item has no recorded vendor value."
end

-- Access and eligibility remain separate: a wearable item may belong to another alt.
function M.Access(g, key)
    local target = ns.db.chars[key]
    local unknown, blocked, transferable = false, false, false
    for _, s in ipairs(g.sources) do
        if s.key == key then return "owned" end
        local bound = s.bound
        if bound == nil and s.place == "equip" and g.bind == 2 then bound = true end
        if bound == true or g.bind == 1 or g.bind == 4 or not ns.SameWorld(s.c, target) then
            blocked = true
        elseif not (s.c.faction and target.faction and s.c.realm and target.realm) then
            unknown = true
        elseif g.bind == 0 or (g.bind == 2 and bound == false) then
            transferable = true
        else unknown = true end
    end
    if transferable then return "transferable" end
    if unknown then return "unknown" end
    return blocked and "blocked" or "unknown"
end

function M.Assess(g, key)
    if g.assessments[key] then return g.assessments[key] end
    local c = ns.db.chars[key]
    local saved = AltsForeverInventoryDB and AltsForeverInventoryDB.chars[key]
    local complete = M.GearComplete(c, saved)
    local result = ns.InventoryAssess(c, g.link, complete)
    if g.category == "gear" and result.other then result.text = "Comparison unavailable" end
    if not g.precise and result.gain ~= nil then
        result.upgrade, result.gain = nil, nil
        result.text = result.trainingUnknown and "Class can equip; exact stats unrecorded" or "Can equip; exact stats unrecorded"
    end
    result.access = M.Access(g, key)
    if not result.pending then g.assessments[key] = result end
    return result
end

function M.Filter(groups, query, mode, target, category)
    query = (query or ""):lower()
    local out, chars = {}, M.Characters()
    for _, g in ipairs(groups) do
        local matches = not category or category == "all" or g.category == category
        for word in query:gmatch("%S+") do
            if not g.search:find(word, 1, true) then matches = false; break end
        end
        if matches and mode == "sell" then
            local advice = M.Advice(g)
            matches = advice == "vendor" or advice == "auction"
        elseif matches and mode ~= "all" then
            matches = false
            for _, e in ipairs(chars) do
                if not target or target == e.key then
                    local r = M.Assess(g, e.key)
                    local available = r.access == "owned" or r.access == "transferable"
                    if (mode == "upgrades" and r.upgrade and r.usable and available)
                        or (mode == "usable" and r.usable)
                        or (mode == "transferable" and r.access == "transferable" and r.usable)
                        or (mode == "later" and r.later)
                        or (mode == "duplicates" and g.total > 1) then matches = true; break end
                end
            end
        end
        if matches then out[#out + 1] = g end
    end
    return out
end
