package analytics

// Overview is the whole home-screen payload.
type Overview struct {
	Period string `json:"period"` // 7d | 30d | 90d
	Days   int    `json:"days"`
	From   string `json:"from"` // first day, India time, YYYY-MM-DD
	To     string `json:"to"`   // last day (today)

	Summary         Summary       `json:"summary"`
	Daily           []DayPoint    `json:"daily"` // one point per day, zero-filled
	StatusBreakdown []StatusCount `json:"status_breakdown"`
	BestSellers     []BestSeller  `json:"best_sellers"`
	TopBuyers       []TopBuyer    `json:"top_buyers"`
	StockAlerts     []StockAlert  `json:"stock_alerts"`
}

type Summary struct {
	Orders            int32    `json:"orders"`           // every order placed in the period
	NewOrders         int32    `json:"new_orders"`       // still waiting for the seller to accept
	ConfirmedOrders   int32    `json:"confirmed_orders"` // accepted or further along
	Revenue           string   `json:"revenue"`          // ex-GST, confirmed orders
	DeliveredRevenue  string   `json:"delivered_revenue"`
	AverageOrderValue string   `json:"average_order_value"`
	UnitsSold         int64    `json:"units_sold"`
	ActiveBuyers      int32    `json:"active_buyers"` // distinct buyers with a confirmed order
	LiveProducts      int32    `json:"live_products"`
	UnsoldProducts    int32    `json:"unsold_products"` // live products with no sale in the period
	Previous          Previous `json:"previous"`        // the equally long period before
	Change            Change   `json:"change"`
}

type Previous struct {
	Orders    int32  `json:"orders"`
	Revenue   string `json:"revenue"`
	UnitsSold int64  `json:"units_sold"`
}

// Change is the percentage change against the previous period; nil when the
// previous period had nothing to compare with.
type Change struct {
	Orders    *float64 `json:"orders"`
	Revenue   *float64 `json:"revenue"`
	UnitsSold *float64 `json:"units_sold"`
}

type DayPoint struct {
	Date    string `json:"date"`
	Orders  int32  `json:"orders"`
	Revenue string `json:"revenue"`
}

type StatusCount struct {
	Status string `json:"status"`
	Orders int32  `json:"orders"`
	Amount string `json:"amount"`
}

type BestSeller struct {
	ProductID      *string `json:"product_id"` // nil when the product was deleted since
	Title          string  `json:"title"`
	Unit           string  `json:"unit"`
	UnitsSold      int64   `json:"units_sold"`
	Revenue        string  `json:"revenue"`
	Orders         int32   `json:"orders"`
	Buyers         int32   `json:"buyers"`
	ShareOfRevenue float64 `json:"share_of_revenue"` // 0-100
	PreviousUnits  int64   `json:"previous_units"`
	Trend          string  `json:"trend"` // up | down | flat | new
	LastSoldAt     string  `json:"last_sold_at"`
}

type TopBuyer struct {
	BuyerBusinessID string  `json:"buyer_business_id"`
	Name            string  `json:"name"`
	Orders          int32   `json:"orders"`
	Revenue         string  `json:"revenue"`
	ShareOfRevenue  float64 `json:"share_of_revenue"`
	LastOrderAt     string  `json:"last_order_at"`
}

type StockAlert struct {
	ProductID      string `json:"product_id"`
	VariantID      string `json:"variant_id"`
	Title          string `json:"title"`
	SKU            string `json:"sku"`
	Unit           string `json:"unit"`
	Available      int32  `json:"available"`
	Status         string `json:"status"` // out_of_stock | low_stock
	SoldLast30Days int64  `json:"sold_last_30_days"`
	DaysOfCover    *int   `json:"days_of_cover"` // nil when it did not sell or is already out
}
