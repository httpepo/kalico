package geo

// countryData lists ISO 3166-1 alpha-2 codes with the names, demonyms-free
// aliases and major cities that identify them in free-text locations.
// Format: CODE|region,region|name;alias;city;city...
const countryData = `
PT|europe|portugal;lisbon;lisboa;porto;braga;coimbra;aveiro;faro;funchal
ES|europe|spain;espana;madrid;barcelona;valencia;seville;sevilla;malaga;bilbao;zaragoza
FR|europe|france;paris;lyon;marseille;toulouse;nantes;bordeaux;lille;nice
DE|europe|germany;deutschland;berlin;munich;munchen;hamburg;frankfurt;cologne;koln;stuttgart;dusseldorf;leipzig;dresden;hannover;nuremberg;nurnberg;karlsruhe
GB|europe|united kingdom;uk;great britain;britain;england;scotland;wales;northern ireland;london;manchester;edinburgh;glasgow;bristol;birmingham;leeds;cambridge uk;oxford;belfast;cardiff
IE|europe|ireland;dublin;cork;galway;limerick
NL|europe|netherlands;the netherlands;holland;nederland;amsterdam;rotterdam;utrecht;the hague;eindhoven;delft
BE|europe|belgium;brussels;bruxelles;antwerp;ghent
LU|europe|luxembourg
CH|europe|switzerland;schweiz;suisse;zurich;geneva;geneve;basel;bern;lausanne;zug
AT|europe|austria;osterreich;vienna;wien;graz;linz;salzburg
IT|europe|italy;italia;rome;roma;milan;milano;turin;torino;naples;bologna;florence;firenze
DK|europe|denmark;danmark;copenhagen;kobenhavn;aarhus
SE|europe|sweden;sverige;stockholm;gothenburg;goteborg;malmo;uppsala
NO|europe|norway;norge;oslo;bergen;trondheim
FI|europe|finland;suomi;helsinki;espoo;tampere;oulu
IS|europe|iceland;reykjavik
PL|europe|poland;polska;warsaw;warszawa;krakow;cracow;wroclaw;gdansk;poznan;lodz;katowice
CZ|europe|czechia;czech republic;prague;praha;brno
SK|europe|slovakia;bratislava
HU|europe|hungary;budapest
RO|europe|romania;bucharest;bucuresti;cluj;cluj napoca;iasi;timisoara
BG|europe|bulgaria;sofia;plovdiv
GR|europe|greece;athens;thessaloniki
HR|europe|croatia;zagreb;split
SI|europe|slovenia;ljubljana
RS|europe|serbia;belgrade;novi sad
BA|europe|bosnia;sarajevo
ME|europe|montenegro;podgorica
MK|europe|north macedonia;skopje
AL|europe|albania;tirana
EE|europe|estonia;tallinn;tartu
LV|europe|latvia;riga
LT|europe|lithuania;vilnius;kaunas
UA|europe|ukraine;kyiv;kiev;lviv;kharkiv;odesa
MD|europe|moldova;chisinau
BY|europe|belarus;minsk
CY|europe|cyprus;limassol;nicosia
MT|europe|malta;valletta
TR|europe,emea|turkey;turkiye;istanbul;ankara;izmir
US|americas,north_america|united states;united states of america;usa;us;new york;nyc;san francisco;sf bay area;bay area;los angeles;seattle;austin;boston;chicago;denver;atlanta;miami;washington dc;portland;san diego;san jose;palo alto;mountain view;cupertino;menlo park;sunnyvale;redwood city;oakland;berkeley;brooklyn;pittsburgh;philadelphia;dallas;houston;phoenix;salt lake city;raleigh;nashville;minneapolis;detroit;boulder;irvine;santa monica;cambridge ma
CA|americas,north_america|canada;toronto;vancouver;montreal;ottawa;calgary;waterloo;edmonton
MX|americas,north_america,latam|mexico;mexico city;ciudad de mexico;cdmx;guadalajara;monterrey
BR|americas,latam|brazil;brasil;sao paulo;rio de janeiro;curitiba;belo horizonte;porto alegre;florianopolis;recife;brasilia;campinas;salvador;fortaleza;goiania;manaus;joinville;londrina;maringa;ribeirao preto;sorocaba;sao jose dos campos;blumenau;niteroi
AR|americas,latam|argentina;buenos aires;cordoba;rosario;mendoza
CL|americas,latam|chile;santiago
CO|americas,latam|colombia;bogota;medellin;cali;barranquilla
PE|americas,latam|peru;lima
UY|americas,latam|uruguay;montevideo
PY|americas,latam|paraguay;asuncion
BO|americas,latam|bolivia;la paz
EC|americas,latam|ecuador;quito;guayaquil
VE|americas,latam|venezuela;caracas
CR|americas,latam|costa rica;san jose cr
PA|americas,latam|panama
GT|americas,latam|guatemala
DO|americas,latam|dominican republic;santo domingo
PR|americas,latam|puerto rico;san juan
IN|apac|india;bangalore;bengaluru;mumbai;delhi;new delhi;gurgaon;gurugram;noida;hyderabad;pune;chennai;kolkata
SG|apac|singapore
AU|apac|australia;sydney;melbourne;brisbane;perth;adelaide;canberra
NZ|apac|new zealand;auckland;wellington;christchurch
JP|apac|japan;tokyo;osaka;kyoto;fukuoka
KR|apac|south korea;korea;seoul;busan
CN|apac|china;beijing;shanghai;shenzhen;hangzhou;guangzhou
HK|apac|hong kong
TW|apac|taiwan;taipei
VN|apac|vietnam;ho chi minh;hanoi
TH|apac|thailand;bangkok
MY|apac|malaysia;kuala lumpur
ID|apac|indonesia;jakarta;bali
PH|apac|philippines;manila;cebu
PK|apac|pakistan;lahore;karachi;islamabad
BD|apac|bangladesh;dhaka
IL|emea|israel;tel aviv;jerusalem;haifa
AE|emea|united arab emirates;uae;dubai;abu dhabi
SA|emea|saudi arabia;riyadh;jeddah
QA|emea|qatar;doha
EG|emea|egypt;cairo
ZA|emea|south africa;cape town;johannesburg
NG|emea|nigeria;lagos;abuja
KE|emea|kenya;nairobi
MA|emea|morocco;casablanca;rabat
`

// usStates maps state names to codes; codes are only trusted after a comma
// ("Austin, TX") because many are also ordinary words.
const usStates = `AL alabama;AK alaska;AZ arizona;AR arkansas;CA california;CO colorado;CT connecticut;
DE delaware;FL florida;GA georgia;HI hawaii;ID idaho;IL illinois;IN indiana;IA iowa;KS kansas;KY kentucky;
LA louisiana;ME maine;MD maryland;MA massachusetts;MI michigan;MN minnesota;MS mississippi;MO missouri;
MT montana;NE nebraska;NV nevada;NH new hampshire;NJ new jersey;NM new mexico;NY new york state;
NC north carolina;ND north dakota;OH ohio;OK oklahoma;OR oregon;PA pennsylvania;RI rhode island;
SC south carolina;SD south dakota;TN tennessee;TX texas;UT utah;VT vermont;VA virginia;WA washington state;
WV west virginia;WI wisconsin;WY wyoming;DC district of columbia`

// brStates are trusted after a comma ("Curitiba, PR") only when the text
// does not already point to another country.
const brStates = `AC;AL;AP;AM;BA;CE;DF;ES;GO;MA;MT;MS;MG;PA;PB;PR;PE;PI;RJ;RN;RS;RO;RR;SC;SP;SE;TO`

// regionPhrases map free-text phrases to region tags.
var regionPhrases = map[string][]string{
	"europe":        {"europe", "european union", "eu", "eea", "european economic area", "cet", "cest", "central european", "europa"},
	"emea":          {"emea"},
	"latam":         {"latam", "latin america", "south america", "america latina", "latinoamerica"},
	"americas":      {"americas", "the americas"},
	"north_america": {"north america", "na only"},
	"apac":          {"apac", "asia pacific", "asia"},
	"worldwide":     {"worldwide", "anywhere", "global", "globally", "anywhere in the world", "work from anywhere", "international", "any location", "all locations", "100 remote worldwide"},
}

// remotePhrases signal remote work in a location field.
var remotePhrases = []string{"remote", "remotely", "anywhere", "worldwide", "work from home", "wfh",
	"distributed", "home based", "home office", "telecommute", "remoto", "remota", "teletrabajo", "fully remote"}
