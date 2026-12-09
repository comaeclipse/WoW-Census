local _, ns = ...
if ns.disabled then return end
local M = ns.InventoryLedger
local PROFESSIONS = { Leatherworking=165, Tailoring=197, Blacksmithing=164, Engineering=202,
    Alchemy=171, Enchanting=333, Inscription=773, Cooking=185, ["First Aid"]=129 }
-- Broad material associations are deliberately labelled as potential use, not a
-- claim that the character has learned a recipe or can gain a skill point.
local MATERIALS = { [5]={197,129}, [6]={165}, [7]={164,202}, [8]={185}, [9]={171,773}, [12]={333} }
local function Line(prof)
    local art=ns.db.profArt and ns.db.profArt[prof]
    return type(art)=="string" and tonumber(art:match("^(%d+);")) or PROFESSIONS[prof]
end
local function MatchingMaterial(id, class, sub, line)
    if id==2318 and line==165 then return true end -- Light Leather, including uncategorized old cache entries
    if class~=7 then return false end
    for _,candidate in ipairs(MATERIALS[sub] or {}) do if candidate==line then return true end end
    return false
end
function M.MaterialUsers(id)
    local _,_,_,_,_,class,sub=C_Item.GetItemInfoInstant(id)
    local out={}
    local needle=","..id..":"
    for _,e in ipairs(M.Characters()) do
        local c=e.c
        for prof,rank in pairs(c.profs or {}) do
            local uses={}
            for recipeProf,known in pairs(c.recipes or {}) do
                if recipeProf==prof or (Line(prof) and Line(recipeProf)==Line(prof)) then
                    for lname in pairs(known) do
                        local raw=ns.db.recipeInfo and ns.db.recipeInfo[recipeProf] and ns.db.recipeInfo[recipeProf][lname]
                        local reagents=type(raw)=="string" and raw:match("^[^;]*;[^;]*;([^;]*)")
                        if reagents and reagents:find(needle,1,true) then
                            uses[#uses+1]=raw:match("^[^;]*;([^;]*)") or lname
                        end
                    end
                end
            end
            if #uses>0 or MatchingMaterial(id,class,sub,Line(prof)) then
                table.sort(uses)
                out[#out+1]={key=e.key,prof=prof,rank=rank,confirmed=#uses>0,recipe=uses[1],count=#uses}
            end
        end
    end
    table.sort(out,function(a,b)
        if a.confirmed~=b.confirmed then return a.confirmed end
        if a.key~=b.key then return a.key<b.key end
        return a.prof<b.prof
    end)
    return out
end

function M.AddUseLines(tt,id,link)
    local users=M.MaterialUsers(id)
    if #users>0 then
        tt:AddLine(" "); tt:AddLine("Your alts: material uses",1,0.83,0.4)
        for _,u in ipairs(users) do
            local label=u.key..(u.key==ns.charKey and " (you)" or "").." - "..u.prof.." "..tostring(u.rank)
            tt:AddLine(label,0.65,1,0.75,true)
            tt:AddLine(u.confirmed and ("  Known recipe: "..u.recipe..(u.count>1 and (" (+"..(u.count-1).." more)") or ""))
                or "  Profession material; usable recipe not verified",0.75,0.78,0.84,true)
        end
        return
    end
    local _,_,_,_,_,class=C_Item.GetItemInfoInstant(id)
    if class~=2 and class~=4 then return end
    local entries={}
    for _,e in ipairs(M.Characters()) do
        if e.key~=ns.charKey then
            local saved=AltsForeverInventoryDB and AltsForeverInventoryDB.chars and AltsForeverInventoryDB.chars[e.key]
            local r=ns.InventoryAssess(e.c,link or ("item:"..id),M.GearComplete(e.c,saved))
            if r.usable or r.trainingUnknown or r.later or r.text=="Needs training" then
                entries[#entries+1]={key=e.key,result=r}
            end
        end
    end
    if #entries==0 then return end
    tt:AddLine(" "); tt:AddLine("Your alts: can use this gear",1,0.83,0.4)
    for _,entry in ipairs(entries) do
        local r=entry.result
        tt:AddLine(entry.key..": "..r.text,0.65,1,0.75,true)
    end
    tt:AddLine("Equip eligibility only; soulbound items cannot be sent to an alt.",0.75,0.78,0.84,true)
end

-- Hook the game's normal item tooltip, independently of the existing skill-up
-- section: grey recipes and capped professions still consume materials.
local marks=setmetatable({},{__mode="k"})
local function OnItem(tt,data)
    if tt~=GameTooltip or not ns.db or not ns.char or ns.db.tooltipsOff or tt:IsForbidden() then return end
    local _,link=tt:GetItem()
    if issecretvalue and issecretvalue(link) then return end
    local id=type(link)=="string" and tonumber(link:match("item:(%d+)")) or (data and data.id)
    if issecretvalue and issecretvalue(id) then return end
    if type(id)~="number" then return end
    local mark=marks[tt]
    if not mark then
        mark={}; marks[tt]=mark
        tt:HookScript("OnTooltipCleared",function() mark.id=nil end)
    end
    if mark.id==id then return end
    mark.id=id
    M.AddUseLines(tt,id,link)
    tt:Show()
end
ns.On("PLAYER_LOGIN",function()
    if TooltipDataProcessor and TooltipDataProcessor.AddTooltipPostCall and Enum.TooltipDataType then
        TooltipDataProcessor.AddTooltipPostCall(Enum.TooltipDataType.Item,OnItem)
    elseif GameTooltip.HookScript then GameTooltip:HookScript("OnTooltipSetItem",OnItem) end
end)
