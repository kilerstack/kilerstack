import XCTest
@testable import Kilerstack

final class PostgrestTests: XCTestCase {
    struct Todo: Codable, Equatable { var id: Int?; var title: String; var done: Bool? }

    func client(_ answer: MockTransport.Answer = .init(200, json: "[]"), schema: String? = nil) throws -> (KilerstackClient, MockTransport) {
        let mock = MockTransport()
        mock.handler = { _ in answer }
        return (try makeClient(mock) { $0.schema = schema }, mock)
    }

    func testSelectWithFilters() async throws {
        let (c, mock) = try client()
        _ = try await c.from("todos").select("id, title, posts(id, text)")
            .eq("done", false).neq("title", "x").gt("id", 1).gte("id", 2).lt("id", 9).lte("id", 8)
            .like("title", pattern: "a%").ilike("title", pattern: "%B").is("deleted_at", nil)
            .in("id", [1, 2, 3]).order("id", ascending: false, nullsFirst: false).order("title").limit(5).execute()
        let r = mock.last
        XCTAssertEqual(r.path, "/p/abc123/rest/v1/todos")
        XCTAssertEqual(r.httpMethod, "GET")
        let q = r.queryItems.map { "\($0.name)=\($0.value ?? "")" }
        XCTAssertEqual(q, ["select=id,title,posts(id,text)", "done=eq.false", "title=neq.x", "id=gt.1", "id=gte.2", "id=lt.9", "id=lte.8",
                           "title=like.a%", "title=ilike.%B", "deleted_at=is.null", "id=in.(1,2,3)",
                           "order=id.desc.nullslast,title.asc", "limit=5"])
    }

    func testPlusAndSpecialCharactersAreEncoded() async throws {
        let (c, mock) = try client()
        _ = try await c.from("t").select().eq("email", "a+b@c.d").in("name", ["a,b", "c d"]).execute()
        XCTAssertTrue(mock.last.rawQuery.contains("email=eq.a%2Bb@c.d") || mock.last.rawQuery.contains("email=eq.a%2Bb%40c.d"))
        XCTAssertEqual(mock.last.query("name"), "in.(\"a,b\",\"c d\")")
    }

    func testArrayRangeAndTextFilters() async throws {
        let (c, mock) = try client()
        _ = try await c.from("t").select()
            .contains("tags", ["a", "b"]).containedBy("tags", ["x"]).overlaps("tags", [1, 2])
            .contains("meta", json: ["k": 1]).contains("period", range: "[1,5)")
            .textSearch("body", query: "cat & dog", config: "english", type: .websearch)
            .not("done", "eq", true).or("a.eq.1,b.eq.2").match(["x": JSONValue.int(1), "y": JSONValue.string("z")]).filter("n", "gte", 5)
            .range(from: 10, to: 19).execute()
        let q = Dictionary(grouping: mock.last.queryItems, by: \.name).mapValues { $0.compactMap(\.value) }
        XCTAssertTrue(q["tags"]!.contains("cs.{a,b}"))
        XCTAssertTrue(q["tags"]!.contains("cd.{x}"))
        XCTAssertEqual(q["meta"], ["cs.{\"k\":1}"])
        XCTAssertEqual(q["period"], ["cs.[1,5)"])
        XCTAssertEqual(q["body"], ["wfts(english).cat & dog"])
        XCTAssertEqual(q["done"], ["not.eq.true"])
        XCTAssertEqual(q["or"], ["(a.eq.1,b.eq.2)"])
        XCTAssertEqual(q["x"], ["eq.1"])
        XCTAssertEqual(q["y"], ["eq.z"])
        XCTAssertEqual(q["n"], ["gte.5"])
        XCTAssertEqual(q["offset"], ["10"])
        XCTAssertEqual(q["limit"], ["10"])
    }

    func testInsertDefaultsToMinimalAndSelectAsksForRows() async throws {
        let (c, mock) = try client(.init(201, json: #"[{"id":1,"title":"milk","done":false}]"#))
        _ = try await c.from("todos").insert(Todo(id: nil, title: "milk", done: nil)).execute()
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.header("Prefer"), "return=minimal")
        XCTAssertEqual(mock.last.header("Content-Type"), "application/json")
        let rows = try await c.from("todos").insert([Todo(id: nil, title: "milk", done: nil)]).select().execute(as: [Todo].self)
        XCTAssertEqual(mock.last.header("Prefer"), "return=representation")
        XCTAssertEqual(mock.last.query("select"), "*")
        XCTAssertEqual(rows, [Todo(id: 1, title: "milk", done: false)])
        XCTAssertEqual(mock.last.bodyJSON.arrayValue?.count, 1)
    }

    func testUpsertUpdateDelete() async throws {
        let (c, mock) = try client(.init(204))
        _ = try await c.from("todos").upsert(Todo(id: 1, title: "a", done: true), onConflict: "id").execute()
        XCTAssertEqual(mock.last.header("Prefer"), "resolution=merge-duplicates,return=minimal")
        XCTAssertEqual(mock.last.query("on_conflict"), "id")
        _ = try await c.from("todos").upsert([Todo(id: 1, title: "a", done: true)], ignoreDuplicates: true).execute()
        XCTAssertEqual(mock.last.header("Prefer"), "resolution=ignore-duplicates,return=minimal")
        _ = try await c.from("todos").update(["done": true]).eq("id", 1).execute()
        XCTAssertEqual(mock.last.httpMethod, "PATCH")
        XCTAssertEqual(mock.last.query("id"), "eq.1")
        _ = try await c.from("todos").delete(count: .exact).eq("id", 1).execute()
        XCTAssertEqual(mock.last.httpMethod, "DELETE")
        XCTAssertEqual(mock.last.header("Prefer"), "return=minimal,count=exact")
    }

    func testCountFromContentRangeAndHead() async throws {
        let (c, mock) = try client(.init(206, json: "[]", headers: ["Content-Range": "0-9/57"]))
        let r = try await c.from("todos").select(count: .exact).execute()
        XCTAssertEqual(r.count, 57)
        XCTAssertEqual(mock.last.header("Prefer"), "count=exact")
        _ = try await c.from("todos").select(head: true, count: .planned).execute()
        XCTAssertEqual(mock.last.httpMethod, "HEAD")
        _ = try await c.from("todos").select("*", count: nil).count(.estimated).execute()
        XCTAssertEqual(mock.last.header("Prefer"), "count=estimated")
        let (d, _) = try client(.init(200, json: "[]"))
        let r2 = try await d.from("todos").select().execute()
        XCTAssertNil(r2.count)
    }

    func testSingleAndMaybeSingle() async throws {
        let (c, mock) = try client(.init(200, json: #"{"id":1,"title":"a"}"#))
        let t = try await c.from("todos").select().eq("id", 1).single().execute(as: Todo.self)
        XCTAssertEqual(mock.last.header("Accept"), "application/vnd.pgrst.object+json")
        XCTAssertEqual(t.title, "a")

        let none = MockTransport.Answer(406, json: #"{"code":"PGRST116","details":"The result contains 0 rows","hint":null,"message":"JSON object requested, multiple (or no) rows returned"}"#)
        let (c2, _) = try client(none)
        let nothing = try await c2.from("todos").select().eq("id", 9).maybeSingle().execute(as: Todo?.self)
        XCTAssertNil(nothing)
        do {
            _ = try await c2.from("todos").select().eq("id", 9).single().execute()
            XCTFail("single() must fail with no rows")
        } catch let e as PostgrestError { XCTAssertEqual(e.code, "PGRST116") }

        let many = MockTransport.Answer(406, json: #"{"code":"PGRST116","details":"The result contains 3 rows","message":"x"}"#)
        let (c3, _) = try client(many)
        do { _ = try await c3.from("todos").select().maybeSingle().execute(); XCTFail("many rows must fail") } catch is PostgrestError {}
    }

    func testErrorMapping() async throws {
        let (c, _) = try client(.init(409, json: #"{"code":"23505","details":"Key (id)=(1) already exists.","hint":null,"message":"duplicate key value"}"#))
        do {
            _ = try await c.from("todos").insert(Todo(id: 1, title: "a", done: nil)).execute()
            XCTFail("expected an error")
        } catch let e as PostgrestError {
            XCTAssertEqual(e.status, 409)
            XCTAssertEqual(e.code, "23505")
            XCTAssertEqual(e.message, "duplicate key value")
            XCTAssertEqual(e.details, "Key (id)=(1) already exists.")
            XCTAssertNil(e.hint)
        }
    }

    func testCSVAndSchemaHeaders() async throws {
        let (c, mock) = try client(.init(200, json: "id,title\n1,a\n"))
        let r = try await c.from("todos").select().csv().execute()
        XCTAssertEqual(mock.last.header("Accept"), "text/csv")
        XCTAssertEqual(r.string, "id,title\n1,a\n")
        _ = try await c.schema("private").from("notes").select().execute()
        XCTAssertEqual(mock.last.header("Accept-Profile"), "private")
        XCTAssertNil(mock.last.header("Content-Profile"))
        _ = try await c.schema("private").from("notes").insert(["id": 1]).execute()
        XCTAssertEqual(mock.last.header("Content-Profile"), "private")
        let (d, m2) = try client(schema: "other")
        _ = try await d.from("x").select().execute()
        XCTAssertEqual(m2.last.header("Accept-Profile"), "other")
    }

    func testRPC() async throws {
        let (c, mock) = try client(.init(200, json: "3"))
        struct Args: Encodable { var a: Int; var b: Int }
        let v = try await c.rpc("add_numbers", params: Args(a: 1, b: 2)).execute(as: Int.self)
        XCTAssertEqual(v, 3)
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.path, "/p/abc123/rest/v1/rpc/add_numbers")
        XCTAssertEqual(mock.last.bodyJSON["b"]?.intValue, 2)
        _ = try await c.rpc("add_numbers", params: Args(a: 1, b: 2), get: true).execute()
        XCTAssertEqual(mock.last.httpMethod, "GET")
        XCTAssertEqual(mock.last.query("a"), "1")
        _ = try await c.rpc("add_numbers", params: ["ids": [1, 2]], head: true).execute()
        XCTAssertEqual(mock.last.httpMethod, "HEAD")
        XCTAssertEqual(mock.last.query("ids"), "{1,2}")
        _ = try await c.rpc("now_fn").filter("x", "eq", 1).limit(1).execute()
        XCTAssertEqual(mock.last.bodyString, "{}")
        XCTAssertEqual(mock.last.query("limit"), "1")
    }

    func testBuilderIsImmutable() async throws {
        let (c, mock) = try client()
        let base = c.from("todos").select().eq("done", false)
        _ = try await base.eq("id", 1).execute()
        XCTAssertNotNil(mock.last.query("id"))
        _ = try await base.execute()
        XCTAssertNil(mock.last.query("id"))
    }

    func testDatesEncodeAsISO8601() async throws {
        let (c, mock) = try client(.init(204))
        struct Row: Encodable { var at: Date }
        _ = try await c.from("t").insert(Row(at: Date(timeIntervalSince1970: 0))).execute()
        XCTAssertEqual(mock.last.bodyJSON["at"]?.stringValue, "1970-01-01T00:00:00.000Z")
    }
}
