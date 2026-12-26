/*
 * Single icon surface for the console. Everything pulls Solar icons through
 * here under app-semantic names, so swapping an icon is a one-line change and
 * the visual vocabulary stays consistent. The "Line Duotone" weight is set
 * once, app-wide, by <SolarProvider> in main.tsx — individual call sites only
 * pick the glyph and the size (Tailwind `className="size-5"`).
 */
import type { ComponentType } from 'react'
import type { IconProps } from '@solar-icons/react'
import {
  HomeSmile,
  Buildings,
  Buildings2,
  Shop,
  ShopMinimalistic,
  UsersGroupRounded,
  UserCircle,
  Logout2,
  Settings,
  Widget,
  AddCircle,
  PenNewSquare,
  TrashBinMinimalistic,
  TicketSale,
  CheckCircle,
  DangerTriangle,
  InfoCircle,
  QuestionCircle,
  CloseCircle,
  Copy,
  Letter,
  Phone,
  Hashtag,
  MapPoint,
  KeyMinimalistic,
  Database,
  ShieldKeyhole,
  MonitorSmartphone,
  Monitor,
  Smartphone,
  Refresh,
  AltArrowLeft,
  AltArrowRight,
  MenuDots,
  HamburgerMenu,
  Bill,
  Wallet,
  Download,
  CodeSquare,
  ArrowRightUp,
  TagPrice,
  BoxMinimalistic,
  ChartSquare,
  Folder,
  Magnifer,
  Scale,
  Scanner,
  History,
  BellBing,
  Delivery,
  Bag4,
  CartLarge2,
  Notebook,
  Maximize,
  Minimize,
  AddSquare,
  MinusSquare,
  RoundTransferHorizontal,
  UserId,
  Diploma,
} from '@solar-icons/react'

/** Shared type for any icon component in this module (Solar forward-ref svg). */
export type IconComponent = ComponentType<IconProps>

// Brand / navigation
export const HomeIcon = HomeSmile
export const TenantIcon = Buildings
export const CompanyIcon = Buildings2
export const BranchIcon = Shop
export const BranchAltIcon = ShopMinimalistic
export const UsersIcon = UsersGroupRounded
export const AccountIcon = UserCircle
export const LogoutIcon = Logout2
export const SettingsIcon = Settings
export const DashboardIcon = Widget
export const CatalogIcon = TagPrice
export const InventoryIcon = BoxMinimalistic
export const ReportsIcon = ChartSquare
export const GroupIcon = Folder
export const SearchIcon = Magnifer
export const UnitIcon = Scale
export const BarcodeIcon = Scanner
export const HistoryIcon = History
export const BellIcon = BellBing
export const SupplierIcon = Delivery
export const OrdersIcon = Bag4
export const PromotionsIcon = TicketSale
// AribOne POS users at the branches — deliberately NOT UsersIcon (Customers) or
// AccountIcon (console members), so the three never look alike.
export const StaffIcon = UserId

// New-order workspace (T21)
export const CartIcon = CartLarge2
export const DeliveryModeIcon = Delivery
export const NotesIcon = Notebook
export const ZenExpandIcon = Maximize
export const ZenCollapseIcon = Minimize
export const QtyIncreaseIcon = AddSquare
export const QtyDecreaseIcon = MinusSquare

// Order detail (T22)
export const TransferIcon = RoundTransferHorizontal

// Actions
export const AddIcon = AddCircle
export const EditIcon = PenNewSquare
export const DeleteIcon = TrashBinMinimalistic
export const CopyIcon = Copy
export const RefreshIcon = Refresh
export const MenuIcon = MenuDots
// Opens the mobile nav drawer. Distinct from MenuIcon, which is the row-actions "⋮".
export const NavMenuIcon = HamburgerMenu

// Status / feedback
export const SuccessIcon = CheckCircle
export const DangerIcon = DangerTriangle
export const InfoIcon = InfoCircle
export const HelpIcon = QuestionCircle
export const CloseIcon = CloseCircle

// Domain
export const EmailIcon = Letter
export const PhoneIcon = Phone
export const TaxIcon = Hashtag
export const AddressIcon = MapPoint
export const SyncTokenIcon = KeyMinimalistic
export const DatabaseIcon = Database
export const SecurityIcon = ShieldKeyhole
export const DeviceIcon = MonitorSmartphone
export const DesktopIcon = Monitor
export const MobileIcon = Smartphone
export const BillingIcon = Bill
export const ReceiptIcon = Bill
export const LicenseIcon = Diploma
export const WalletIcon = Wallet
export const DownloadIcon = Download
export const RuntimeIcon = CodeSquare
export const ExternalLinkIcon = ArrowRightUp

// Directional — in RTL the "forward / next" arrow points left. Components that
// mean a literal physical direction import these explicitly.
export const ArrowLeading = AltArrowLeft
export const ArrowTrailing = AltArrowRight
