"""Lua 5.1 integration tests using the installed upgrade engine and real saved inventory."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from lupa.lua51 import LuaRuntime
from install import HERE, DEFAULT, prepare

SAVED = next((DEFAULT.parents[2] / "WTF/Account").glob("*/SavedVariables/AltsForever.lua"), None)

BOOT = r'''
function wipe(t) for k in pairs(t) do t[k] = nil end return t end
issecretvalue = function() return false end
time = function() return 1800000000 end
date = function(_, t) return tostring(t) end
ITEMS = {}
local function Get(item)
    local id = type(item) == "number" and item or tonumber(tostring(item):match("item:(%d+)"))
    return id, ITEMS[id] or { name = "Item " .. tostring(id), class = 7, sub = 0, loc = "", level = 1, bind = 0, stats = {} }
end
C_Item = {}
function C_Item.GetItemInfoInstant(item)
    local id,i = Get(item); return id, "type", "subtype", i.loc, "icon", i.class, i.sub
end
function C_Item.GetItemInfo(item)
    local id,i = Get(item)
    if i.loading then return nil end
    return i.name, "item:" .. id, i.quality or 2, 20, i.level, "type", "subtype", 1, i.loc, "icon", i.sellPrice or 0, i.class, i.sub, i.bind
end
function C_Item.GetItemStats(item) local _,i=Get(item); if i.loading then return nil end; return i.stats end
function C_Item.IsItemDataCachedByID(id) return not (ITEMS[id] and ITEMS[id].loading) end
function C_Item.RequestLoadItemDataByID() end
C_TooltipInfo = { GetHyperlink = function(item) local _,i=Get(item); if i.noTooltip then return nil end; return { lines=i.lines or {} } end }
LOCALIZED_CLASS_NAMES_MALE = { MAGE="Mage", WARRIOR="Warrior", WARLOCK="Warlock", HUNTER="Hunter", ROGUE="Rogue" }
LOCALIZED_CLASS_NAMES_FEMALE = LOCALIZED_CLASS_NAMES_MALE
Enum = {}
ns = { L=setmetatable({}, {__index=function(_,k) return k end}), version=0, craftVersion=0,
    db={chars={}}, CARRIED_BAGS={0,1,2,3,4}, BANK_TABS={-1,5,6,7,8,9,10,11}, handlers={} }
function ns.On(event, f) ns.handlers[event] = f end
function ns.SlotItem(v) if not v or v==0 then return nil end return math.floor(v/1000), v%1000 end
function ns.SameWorld(a,b) return a.faction == b.faction and a.realm == b.realm end
function ns.ProfKey(_, name) return name end
function ns.GamePattern(name, fallback)
    if name == "ITEM_MIN_SKILL" then return "^Requires (.+) %((%d+)%)$", {1,2} end
    if name == "ITEM_CLASSES_ALLOWED" then return "^Classes: (.+)$", {1} end
    if name == "ITEM_SET_NAME" then return "^(.+) %((%d+)/(%d+)%)$", {1,2,3} end
    if name == "ITEM_SET_BONUS" then return "^Set: (.+)$", {1} end
    return "^%((%d+)%) Set: (.+)$", {1,2}
end
function ns.MatchArgs(text, pattern, at)
    local a,b,c=text:match(pattern); local values={a,b,c}; return values[at[1]],values[at[2]],values[at[3]]
end
function item(id, class, sub, loc, stats, level, bind)
    ITEMS[id]={ name="Fixture "..id, class=class, sub=sub, loc=loc, stats=stats or {}, level=level or 1, bind=bind or 2 }
    return "item:"..id
end
function character(class, level, gear)
    return {class=class, level=level, gear=gear, skills={[95]=1,[415]=1,[414]=1,[413]=1,[136]=1,[43]=1,[44]=1,[55]=1,[172]=1}, profs={}, faction="Alliance", realm="normal"}
end
'''


class InventoryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.prepared = prepare(DEFAULT)

    def setUp(self):
        self.lua = LuaRuntime(unpack_returned_tuples=True)
        self.lua.execute(BOOT)
        self.load(self.prepared["Upgrades.lua"])
        self.load((HERE / "InventoryModel.lua").read_text())

    def load(self, source):
        self.lua.eval("function(s) local f,e=loadstring(s); assert(f,e); f('AltsForever',ns) end")(source)

    def test_armor_class_level_and_explicit_non_upgrade(self):
        self.lua.execute('''
            local mail=item(1,4,3,"INVTYPE_CHEST",{ITEM_MOD_STAMINA_SHORT=2})
            assert(ns.InventoryAssess(character("MAGE",18,{}),mail,true).text=="Cannot equip")
            assert(ns.InventoryAssess(character("WARLOCK",18,{}),mail,true).usable==false)
            assert(ns.InventoryAssess(character("WARRIOR",19,{}),mail,true).upgrade)
            assert(ns.InventoryAssess(character("HUNTER",19,{}),mail,true).text=="Requires level 40")
            local old=item(2,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=20})
            local weak=item(3,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=1})
            local r=ns.InventoryAssess(character("MAGE",18,{[5]=old}),weak,true)
            assert(r.usable and not r.upgrade and r.gain<0 and r.replaced==old)
        ''')

    def test_unknown_empty_slot_training_and_profession(self):
        self.lua.execute('''
            local robe=item(1,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=2})
            assert(ns.InventoryAssess(character("MAGE",18,{}),robe,false).text:find("not recorded"))
            assert(ns.InventoryAssess(character("MAGE",18,{}),robe,true).empty)
            local c=character("MAGE",18,{}); c.skills=nil
            local r=ns.InventoryAssess(c,robe,true); assert(r.trainingUnknown and r.usable==nil)
            ITEMS[1].lines={{leftText="Requires Tailoring (75)"}}
            assert(ns.InventoryAssess(c,robe,true).text=="Requires Tailoring 75")
            ITEMS[1].lines={{leftText="Classes: Warrior"}}
            assert(ns.InventoryAssess(c,robe,true).text=="Cannot equip")
        ''')

    def test_pair_slots_weapons_and_loading(self):
        self.lua.execute('''
            local old=item(1,4,0,"INVTYPE_FINGER",{ITEM_MOD_INTELLECT_SHORT=2})
            local best=item(2,4,0,"INVTYPE_FINGER",{ITEM_MOD_INTELLECT_SHORT=10})
            local new=item(3,4,0,"INVTYPE_FINGER",{ITEM_MOD_INTELLECT_SHORT=5})
            local c=character("MAGE",18,{[11]=old,[12]=best})
            local r=ns.InventoryAssess(c,new,true); assert(r.slot==11 and r.upgrade)
            local sword=item(4,2,7,"INVTYPE_WEAPON",{ITEM_MOD_DAMAGE_PER_SECOND_SHORT=4})
            local two=item(5,2,8,"INVTYPE_2HWEAPON",{ITEM_MOD_DAMAGE_PER_SECOND_SHORT=10})
            local w=character("WARRIOR",19,{[16]=sword})
            assert(ns.InventoryAssess(w,two,true).text:find("comparison unavailable"))
            ITEMS[3].loading=true; assert(ns.InventoryAssess(c,new,true).pending)
            ITEMS[3].loading=false; ITEMS[3].noTooltip=true; assert(ns.InventoryAssess(c,new,true).pending)
        ''')

    def test_transfer_and_false_binding(self):
        self.lua.execute('''
            local a=character("MAGE",18,{}); local b=character("WARLOCK",18,{})
            ns.db.chars={A=a,B=b}; ns.charKey="A"
            local g={bind=2,sources={{key="A",c=a,place="bags",bound=false}}}
            assert(ns.InventoryLedger.Access(g,"A")=="owned")
            assert(ns.InventoryLedger.Access(g,"B")=="transferable")
            g.sources[1].bound=nil; assert(ns.InventoryLedger.Access(g,"B")=="unknown")
            g.sources[1].bound=true; assert(ns.InventoryLedger.Access(g,"B")=="blocked")
            g.sources[1].bound=false; b.faction="Horde"; assert(ns.InventoryLedger.Access(g,"B")=="blocked")
        ''')

    def test_variants_counts_and_filters(self):
        self.lua.execute('''
            item(1,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=5})
            local a=character("MAGE",18,{}); local b=character("WARLOCK",18,{})
            a.bags={[1]=2}; a.layout={[0]={1001,1001}}
            a.links={[0]={[1]="item:1:variantA",[2]="item:1:variantB"}}
            b.mail={[1]=1}; ns.db.chars={A=a,B=b}; ns.charKey="A"
            AltsForeverInventoryDB={chars={A={slots={[0]={{id=1,count=1,link="item:1:variantA",variant="item:1:variantA",bound=false}}}}}}
            local groups=ns.InventoryLedger.Build("all"); assert(#groups==3)
            assert(#ns.InventoryLedger.Build()==2) -- default bags excludes mail and equipped gear
            local total=0; for _,g in ipairs(groups) do total=total+g.total end; assert(total==3)
            assert(#ns.InventoryLedger.Filter(groups,"Fixture 1","all")==3)
            assert(#ns.InventoryLedger.Filter(groups,"nothing","all")==0)
            assert(#ns.InventoryLedger.Filter(groups,"","upgrades","B")==0) -- empty slot not confirmed
        ''')

    def test_actual_saved_inventory_exact_totals(self):
        if SAVED is None:
            self.skipTest("No local Alts Forever save available")
        self.lua.execute(SAVED.read_text(encoding="utf-8-sig"))
        result = self.lua.execute('''
            ns.db=AltsForeverDB; ns.charKey=next(ns.db.chars); ns.char=ns.db.chars[ns.charKey]
            local expected=0
            for _,c in pairs(ns.db.chars) do
                for _,place in ipairs({"bags"}) do
                    for _,n in pairs(c[place] or {}) do expected=expected+n end
                end
            end
            local groups=ns.InventoryLedger.Build(); local actual=0
            for _,g in ipairs(groups) do actual=actual+g.total end
            assert(actual==expected,actual.." vs "..expected)
            local count=0; for _ in pairs(ns.db.chars) do count=count+1 end
            assert(#ns.InventoryLedger.Characters()==count)
            return #groups, actual, count
        ''')
        print(f"Real saved inventory: {result[0]} variants, {result[1]} total items across {result[2]} characters; counts reconcile.")

    def test_categories_and_bags_only_even_when_same_item_is_equipped(self):
        self.lua.execute('''
            local robe=item(1,4,1,"INVTYPE_CHEST",{})
            item(2,7,0,"",{}); item(3,12,0,"",{})
            local c=character("MAGE",18,{[5]=robe})
            c.bags={[1]=1,[2]=4,[3]=1}; c.equip={[1]=1}; c.bank={[2]=10}; c.mail={[2]=20}
            ns.db.chars={A=c}; ns.charKey="A"
            local groups=ns.InventoryLedger.Build()
            local total=0
            for _,g in ipairs(groups) do
                total=total+g.total
                for _,s in ipairs(g.sources) do assert(s.place=="bags") end
            end
            assert(total==6 and #groups==3)
            assert(#ns.InventoryLedger.Filter(groups,"","all",nil,"gear")==1)
            assert(#ns.InventoryLedger.Filter(groups,"","all",nil,"materials")==1)
            assert(#ns.InventoryLedger.Filter(groups,"","all",nil,"other")==1)
            assert(#ns.InventoryLedger.Filter(groups,"","all",nil,"all")==3)
        ''')

    def test_sale_advice_blocks_unknown_stale_variants_and_upgrades(self):
        self.lua.execute('''
            local weak=item(1,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=1})
            local strong=item(2,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=10})
            local c=character("MAGE",18,{[5]=strong})
            ns.db.chars={A=c}; ns.charKey="A"
            local g={link=weak,loaded=true,precise=true,category="gear",bind=2,sellPrice=100,
                assessments={},sources={{key="A",c=c,place="bags",bound=false}}}
            assert(ns.InventoryLedger.Advice(g)=="review")
            AltsForeverInventoryDB={chars={A={gearComplete=true,gear=c.gear,equipAt=time()}}}
            assert(ns.InventoryLedger.Advice(g)=="auction")
            g.sources[1].bound=true; assert(ns.InventoryLedger.Advice(g)=="vendor")
            g.sources[1].bound=nil; assert(ns.InventoryLedger.Advice(g)=="review")
            g.sources[1].bound=false; AltsForeverInventoryDB.chars.A.equipAt=time()-90000
            assert(ns.InventoryLedger.Advice(g)=="review")
            AltsForeverInventoryDB.chars.A.equipAt=time(); g.precise=false
            assert(ns.InventoryLedger.Advice(g)=="review")
            g.precise=true
            local b=character("MAGE",18,{[5]=item(3,4,1,"INVTYPE_CHEST",{})})
            ns.db.chars.B=b
            assert(ns.InventoryLedger.Advice(g)=="keep")
            assert(#ns.InventoryLedger.Filter({g},"","sell","A")==0) -- B's upgrade cannot be hidden by selecting A
        ''')

    def test_materials_and_quest_items_are_not_called_safe_to_sell(self):
        self.lua.execute('''
            local g={loaded=true,category="materials",class=7,sources={}}
            assert(ns.InventoryLedger.Advice(g)=="keep")
            g.category="other"; g.class=12; g.quality=0; g.sellPrice=100
            assert(ns.InventoryLedger.Advice(g)=="review")
            g.class=15; assert(ns.InventoryLedger.Advice(g)=="vendor")
            g.quality=3; assert(ns.InventoryLedger.Advice(g)=="review")
        ''')

    def test_material_users_include_profession_fallback_and_grey_known_recipes(self):
        self.load((HERE / "InventoryUses.lua").read_text())
        self.lua.execute('''
            item(2318,7,6,"",{})
            local a=character("MAGE",18,{})
            local b=character("WARLOCK",18,{})
            local c=character("WARRIOR",19,{})
            a.profs={Leatherworking=75}; a.profMax={Leatherworking=75}
            b.profs={Tailoring=50}; c.profs={Engineering=40}
            b.recipes={Tailoring={["leather recipe"]=1}}
            ns.db.recipeInfo={Tailoring={["leather recipe"]="1;Leather Recipe;,2318:2;123;1;1"}}
            ns.db.chars={A=a,B=b,C=c}; ns.charKey="C"
            local users=ns.InventoryLedger.MaterialUsers(2318)
            assert(#users==2)
            assert(users[1].key=="B" and users[1].confirmed)
            assert(users[2].key=="A" and not users[2].confirmed)
            -- Different item IDs must not match by substring.
            item(231,7,0,"",{})
            assert(#ns.InventoryLedger.MaterialUsers(231)==0)
            -- Localized profession names resolve by recorded skill line.
            a.profs={Lederverarbeitung=75}; ns.db.profArt={Lederverarbeitung="165;123"}
            users=ns.InventoryLedger.MaterialUsers(2318)
            assert(#users==2 and users[2].prof=="Lederverarbeitung")
        ''')

    def test_normal_bag_tooltip_includes_material_users_once_per_tooltip(self):
        self.lua.execute('''
            item(2318,7,6,"",{})
            ns.charKey="A"; ns.char=character("MAGE",18,{})
            local alt=character("WARRIOR",19,{}); alt.profs={Leatherworking=60}
            ns.db.chars={A=ns.char,B=alt}
            GameTooltip={lines={},scripts={}}
            function GameTooltip:GetItem() return "Light Leather","item:2318" end
            function GameTooltip:IsForbidden() return false end
            function GameTooltip:AddLine(text) self.lines[#self.lines+1]=text end
            function GameTooltip:Show() end
            function GameTooltip:HookScript(event,fn) self.scripts[event]=fn end
            Enum.TooltipDataType={Item=0}
            TooltipDataProcessor={AddTooltipPostCall=function(_,fn) bagTooltipCallback=fn end}
        ''')
        self.load((HERE / "InventoryUses.lua").read_text())
        self.lua.execute('''
            ns.handlers.PLAYER_LOGIN()
            bagTooltipCallback(GameTooltip,{id=2318})
            local count=#GameTooltip.lines; assert(count>0)
            local found=false
            for _,text in ipairs(GameTooltip.lines) do if text:find("B - Leatherworking 60",1,true) then found=true end end
            assert(found)
            bagTooltipCallback(GameTooltip,{id=2318}); assert(#GameTooltip.lines==count)
            GameTooltip.scripts.OnTooltipCleared(); GameTooltip.lines={}
            bagTooltipCallback(GameTooltip,{id=2318}); assert(#GameTooltip.lines==count)
            ns.db.tooltipsOff=true; GameTooltip.lines={}; GameTooltip.scripts.OnTooltipCleared()
            bagTooltipCallback(GameTooltip,{id=2318}); assert(#GameTooltip.lines==0)
        ''')

    def test_zero_score_is_not_an_upgrade_and_tooltip_behavior_preserved(self):
        self.lua.execute('''
            local old=item(1,4,1,"INVTYPE_CHEST",{})
            local new=item(2,4,1,"INVTYPE_CHEST",{})
            local c=character("MAGE",18,{[5]=old})
            assert(not ns.InventoryAssess(c,new,true).upgrade)
            ns.db.chars={A=c}; ns.charKey="A"; ns.char=c
            function ns.TipHidden() return false end
            function ns.ListName(key) return key end
            local tt={AddLine=function() error("Original tooltip must hide a non-upgrade") end}
            ns.AddUpgradeLines(tt,2,{hyperlink=new,lines={}})
        ''')

    def test_capture_keeps_unbound_false_and_confirms_gear_completeness(self):
        self.lua.execute('''
            ns.charKey="A"; ns.char=character("MAGE",18,{})
            ItemLocation={CreateFromBagAndSlot=function() return {} end}
            C_Container={GetContainerNumSlots=function(bag) return bag==0 and 1 or 0 end,
                GetContainerItemInfo=function() return {itemID=1,stackCount=1,hyperlink="item:1",isBound=false} end}
            GetInventoryItemID=function() return nil end
            GetInventoryItemLink=function() return nil end
        ''')
        self.load((HERE / "InventoryCapture.lua").read_text())
        self.lua.execute('''
            ns.handlers.PLAYER_LOGIN()
            assert(AltsForeverInventoryDB.chars.A.slots[0][1].bound==false)
            assert(AltsForeverInventoryDB.chars.A.gearComplete)
            GetInventoryItemID=function(_,slot) return slot==5 and 1 end
            ns.handlers.PLAYER_EQUIPMENT_CHANGED()
            assert(not AltsForeverInventoryDB.chars.A.gearComplete)
        ''')

    def test_window_commands_filters_pagination_and_detail_panel(self):
        self.lua.execute(r'''
            frames={}
            local methods={}
            local mt={__index=function(t,k) return methods[k] or (k:match("^[A-Z]") and function() end) or nil end}
            function CreateFrame(kind,name,parent,template)
                local f=setmetatable({scripts={},parent=parent,shown=true,text="",name=name},mt)
                frames[#frames+1]=f; if name then _G[name]=f end; return f
            end
            function methods:SetScript(k,fn) self.scripts[k]=fn end
            function methods:GetParent() return self.parent end
            function methods:CreateFontString() return CreateFrame("FontString",nil,self) end
            function methods:CreateTexture() return CreateFrame("Texture",nil,self) end
            function methods:SetText(s) self.text=s; if self.scripts.OnTextChanged then self.scripts.OnTextChanged(self) end end
            function methods:GetText() return self.text end
            function methods:SetHeight(h) self.height=h end
            function methods:SetBackdropColor(...) self.backdropColor={...} end
            function methods:SetColorTexture(...) self.color={...} end
            function methods:GetHeight() return self.height or 800 end
            function methods:GetWidth() return 1400 end
            function methods:GetStringHeight() return 130 end
            function methods:IsShown() return self.shown end
            function methods:Show() local before=self.shown; self.shown=true; if not before and self.scripts.OnShow then self.scripts.OnShow(self) end end
            function methods:Hide() self.shown=false; if self.scripts.OnHide then self.scripts.OnHide(self) end end
            function methods:SetShown(on) self.shown=on end
            UIParent=CreateFrame("Frame","UIParent")
            GameTooltip=CreateFrame("GameTooltip")
            IsShiftKeyDown=function() return false end
            ChatEdit_InsertLink=function() end
            ns.EscapeCloses=function() end
            ns.ToggleOverview=function() AltsForeverFrame=AltsForeverFrame or CreateFrame("Frame","AltsForeverFrame") end
            SlashCmdList={ALTSFOREVER=function() end}
            ns.db.chars={A=character("MAGE",18,{})}; ns.charKey="A"; ns.char=ns.db.chars.A
            ns.char.bags={}; ns.char.layout={[0]={}}
            for id=1,90 do
                item(id,4,1,"INVTYPE_CHEST",{ITEM_MOD_INTELLECT_SHORT=id})
                ns.char.bags[id]=1; ns.char.layout[0][id]=id*1000+1
            end
            function click(text)
                for _,f in ipairs(frames) do if f.text==text and f.scripts.OnClick then f.scripts.OnClick(f); return end end
                error("Button missing: "..text)
            end
        ''')
        self.load((HERE / "InventoryUI.lua").read_text())
        self.lua.execute('''
            SlashCmdList.ALTSFOREVER("inventory")
            assert(AltsForeverInventoryFrame:IsShown())
            assert(AltsForeverInventoryFrame.backdropColor[4]==1)
            assert(AltsForeverInventoryFrame.background.color[4]==1)
            click("Next >"); click("< Previous")
            click("For: all characters"); click("For: A")
            click("Materials"); click("Other"); click("All bags"); click("Gear")
            click("Upgrades"); click("Sell candidates"); click("All items")
            local exercised=0
            for _,f in ipairs(frames) do
                if f.group and f.scripts.OnEnter then f.scripts.OnEnter(f); f.scripts.OnClick(f); exercised=exercised+1 end
            end
            assert(exercised>0)
            ns.ToggleOverview(); assert(AltsForeverFrame.inventoryLedgerButton)
            AltsForeverFrame.inventoryLedgerButton.scripts.OnClick()
            assert(not AltsForeverInventoryFrame:IsShown())
            SlashCmdList.ALTSFOREVERINVENTORY(); assert(AltsForeverInventoryFrame:IsShown())
        ''')

    def test_installer_repeatable_and_rejects_incompatible_engine(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, text in self.prepared.items():
                (root / name).write_text(text, encoding="utf-8")
            self.assertEqual(prepare(root), self.prepared)
            (root / "Upgrades.lua").write_text("-- incompatible", encoding="utf-8")
            with self.assertRaises(ValueError):
                prepare(root)


if __name__ == "__main__":
    unittest.main(verbosity=2)
